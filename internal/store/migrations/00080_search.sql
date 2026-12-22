-- +goose Up
-- Forge-wide search (docs/design/search.md): issues and pull requests,
-- repos and orgs, across everything the caller can read. Postgres answers
-- it for now: these are its text indexes. Issues already have one
-- (issues_search, 00036); comments, repos and orgs get theirs here.
-- Visibility is RLS's, as for every read: search adds no rules of its own.

-- pg_trgm is a trusted extension, so the migration role can create it.
CREATE EXTENSION IF NOT EXISTS pg_trgm;

-- An issue matches its comments' words too.
-- +goose StatementBegin
CREATE FUNCTION hagane_comment_search(body text) RETURNS tsvector
LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
  SELECT to_tsvector('simple'::regconfig, left(body, 20000))
$$;
-- +goose StatementEnd
CREATE INDEX issue_comments_search ON issue_comments USING gin (hagane_comment_search(body)) WHERE deleted_at IS NULL;

-- A repo's name (whole, and split at - _ . so "web-site" matches "site"),
-- its topics, then its description.
-- +goose StatementBegin
CREATE FUNCTION hagane_repo_search(name text, topics text[], description text) RETURNS tsvector
LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
  SELECT setweight(to_tsvector('simple'::regconfig, name || ' ' || regexp_replace(name, '[-_.]+', ' ', 'g')), 'A')
      || setweight(to_tsvector('simple'::regconfig, array_to_string(topics, ' ')), 'B')
      || setweight(to_tsvector('simple'::regconfig, left(description, 2000)), 'C')
$$;
-- +goose StatementEnd
CREATE INDEX repos_search ON repos USING gin (hagane_repo_search(name, topics, description)) WHERE deleted_at IS NULL;
-- Fragments of a name: "widg" finds widgets.
CREATE INDEX repos_name_trgm ON repos USING gin (lower(name) gin_trgm_ops) WHERE deleted_at IS NULL;
CREATE INDEX repos_topics ON repos USING gin (topics) WHERE deleted_at IS NULL;

CREATE INDEX orgs_login_trgm ON orgs USING gin (lower(login) gin_trgm_ops) WHERE deleted_at IS NULL;
CREATE INDEX orgs_name_trgm ON orgs USING gin (lower(name) gin_trgm_ops) WHERE deleted_at IS NULL;

-- +goose Down
DROP INDEX orgs_name_trgm;
DROP INDEX orgs_login_trgm;
DROP INDEX repos_topics;
DROP INDEX repos_name_trgm;
DROP INDEX repos_search;
DROP FUNCTION hagane_repo_search(text, text[], text);
DROP INDEX issue_comments_search;
DROP FUNCTION hagane_comment_search(text);
-- pg_trgm stays: dropping an extension other things may use is not this
-- migration's to do.
