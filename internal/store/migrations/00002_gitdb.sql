-- +goose Up
-- Hagane's repos live in gitdb. One gitdb org per Hagane org (gitdb_org,
-- gitdb's lowercase name rules), and each repo records gitdb's int64 id
-- once gitdb has created it. The gitdb path of a live repo is
-- gitdb_org/lower(name); a soft-deleted repo is renamed in gitdb to a
-- tombstone (deleted-<uuid>) so its name is free, and back on restore.
ALTER TABLE orgs ADD COLUMN gitdb_org text;
UPDATE orgs SET gitdb_org = lower(login) WHERE gitdb_org IS NULL;
ALTER TABLE orgs ALTER COLUMN gitdb_org SET NOT NULL;
CREATE UNIQUE INDEX orgs_gitdb_org ON orgs (gitdb_org);

ALTER TABLE repos ADD COLUMN gitdb_id bigint;
CREATE UNIQUE INDEX repos_gitdb_id ON repos (gitdb_id);

-- gitdb's repo name rules, case-insensitively: a letter or digit first,
-- no "..", not ending in "." or ".git".
ALTER TABLE repos ADD CONSTRAINT repos_name_gitdb CHECK (
  name ~ '^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$' AND name !~ '\.\.' AND name !~ '\.$' AND lower(name) !~ '\.git$');

-- +goose Down
ALTER TABLE repos DROP CONSTRAINT repos_name_gitdb;
DROP INDEX repos_gitdb_id;
ALTER TABLE repos DROP COLUMN gitdb_id;
DROP INDEX orgs_gitdb_org;
ALTER TABLE orgs DROP COLUMN gitdb_org;
