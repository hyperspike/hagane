-- +goose Up
-- Commit statuses: what CI (or anyone with repo.statuses.write) says of a
-- commit, by context. Each POST adds a row; a commit's status in a context
-- is its latest. The required_status_checks rule (internal/rules) blocks a
-- merge until the head's required contexts succeed.
CREATE TABLE commit_statuses (
  id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  seq           bigint NOT NULL GENERATED ALWAYS AS IDENTITY,
  repo_id       uuid NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
  sha           text NOT NULL CHECK (sha ~ '^[0-9a-f]{40}([0-9a-f]{24})?$'),
  context       text NOT NULL CHECK (length(context) BETWEEN 1 AND 255),
  state         text NOT NULL CHECK (state IN ('pending', 'success', 'failure', 'error')),
  description   text NOT NULL DEFAULT '' CHECK (length(description) <= 1024),
  target_url    text NOT NULL DEFAULT '' CHECK (length(target_url) <= 2048),
  creator_id    uuid REFERENCES principals(id) ON DELETE SET NULL,
  on_behalf_of  uuid REFERENCES principals(id) ON DELETE SET NULL,
  created_at    timestamptz NOT NULL
);
CREATE INDEX commit_statuses_latest ON commit_statuses (repo_id, sha, context, seq DESC);

ALTER TABLE commit_statuses ENABLE ROW LEVEL SECURITY;
CREATE POLICY commit_statuses_read ON commit_statuses FOR SELECT TO hagane_app
  USING ('repo.contents.read' = ANY(hagane_request_repo_perms(repo_id)));
CREATE POLICY commit_statuses_insert ON commit_statuses FOR INSERT TO hagane_app
  WITH CHECK ('repo.statuses.write' = ANY(hagane_request_repo_perms(repo_id))
    AND creator_id = hagane_current_principal());
GRANT SELECT, INSERT ON commit_statuses TO hagane_app;

-- +goose Down
DROP TABLE commit_statuses;
