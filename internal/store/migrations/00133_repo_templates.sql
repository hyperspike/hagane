-- +goose Up
-- Template repos: a repo marked as one can start others. A repo made from
-- a template gets the template's files from its default branch as its
-- first commit, not its history (as on GitHub, Gitea and GitLab).
ALTER TABLE repos ADD COLUMN is_template boolean NOT NULL DEFAULT false;

-- +goose Down
ALTER TABLE repos DROP COLUMN is_template;
