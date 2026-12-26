-- +goose Up
-- GitLab connections (docs/design/importers.md §8, M5): a group access
-- token, or a person's, as a bearer. GitLab has nothing like a GitHub App,
-- so auth 'app' is GitHub's alone. OAuth applications come later.
ALTER TABLE import_connections DROP CONSTRAINT import_connections_kind_check,
  ADD CONSTRAINT import_connections_kind_check CHECK (kind IN ('github', 'gitlab')),
  ADD CONSTRAINT import_connections_gitlab_token CHECK (kind = 'github' OR auth = 'token');

-- +goose Down
DELETE FROM import_connections WHERE kind = 'gitlab';
ALTER TABLE import_connections DROP CONSTRAINT import_connections_gitlab_token,
  DROP CONSTRAINT import_connections_kind_check,
  ADD CONSTRAINT import_connections_kind_check CHECK (kind = 'github');
