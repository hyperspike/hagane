-- +goose Up
-- Gitea and Forgejo connections (docs/design/importers.md §8, M6): a
-- person's access token, sent as Gitea takes one. Their APIs are one for
-- what an import reads; the kind says which it is, for a person.
ALTER TABLE import_connections DROP CONSTRAINT import_connections_kind_check,
  ADD CONSTRAINT import_connections_kind_check CHECK (kind IN ('github', 'gitlab', 'gitea', 'forgejo')),
  DROP CONSTRAINT import_connections_forge_auth,
  ADD CONSTRAINT import_connections_forge_auth CHECK (kind = 'github' AND auth IN ('app', 'token') OR kind = 'gitlab' AND auth IN ('token', 'oauth')
    OR kind IN ('gitea', 'forgejo') AND auth = 'token');

-- +goose Down
DELETE FROM import_connections WHERE kind IN ('gitea', 'forgejo');
ALTER TABLE import_connections DROP CONSTRAINT import_connections_forge_auth,
  ADD CONSTRAINT import_connections_forge_auth CHECK (kind = 'github' AND auth IN ('app', 'token') OR kind = 'gitlab' AND auth IN ('token', 'oauth')),
  DROP CONSTRAINT import_connections_kind_check,
  ADD CONSTRAINT import_connections_kind_check CHECK (kind IN ('github', 'gitlab'));
