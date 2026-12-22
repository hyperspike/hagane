-- +goose Up
-- Stacked pull requests: a pull request stacked on another has the
-- other's head as its base. When the one below merges, those above it are
-- restacked (restackPull): mergePull does that at once, and a merge by
-- the merge queue or by a push leaves a row here for the restack worker,
-- which runs restackPull as whoever merged.
CREATE TABLE pull_restacks (
  issue_id        uuid PRIMARY KEY REFERENCES pulls(issue_id) ON DELETE CASCADE, -- the merged pull request
  repo_id         uuid NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
  queued_at       timestamptz NOT NULL,
  next_attempt_at timestamptz NOT NULL,
  attempts        int NOT NULL DEFAULT 0,
  last_error      text NOT NULL DEFAULT ''
);
CREATE INDEX pull_restacks_due ON pull_restacks (next_attempt_at);
ALTER TABLE pull_restacks ENABLE ROW LEVEL SECURITY;

-- +goose StatementBegin
CREATE FUNCTION hagane_pull_restack_queue() RETURNS trigger
LANGUAGE plpgsql SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF EXISTS (SELECT 1 FROM pulls u JOIN issues i ON i.id = u.issue_id
             WHERE u.repo_id = NEW.repo_id AND u.base_ref = NEW.head_ref AND u.merged_at IS NULL
               AND i.state = 'open' AND i.deleted_at IS NULL) THEN
    INSERT INTO pull_restacks (issue_id, repo_id, queued_at, next_attempt_at)
    VALUES (NEW.issue_id, NEW.repo_id, NEW.merged_at, NEW.merged_at)
    ON CONFLICT (issue_id) DO NOTHING;
  END IF;
  RETURN NULL;
END $$;
-- +goose StatementEnd
-- A fork's head is no branch here: nothing in this repo is stacked on it.
CREATE TRIGGER pulls_restack AFTER UPDATE OF merged_at ON pulls
FOR EACH ROW WHEN (OLD.merged_at IS NULL AND NEW.merged_at IS NOT NULL AND NOT NEW.cross_repo)
EXECUTE FUNCTION hagane_pull_restack_queue();

-- +goose StatementBegin
-- The restacks due: each merged pull request's repo, who merged it (as
-- the auto-merge worker's principal), and the open pull requests still
-- based on its head.
CREATE FUNCTION hagane_restack_due(now_at timestamptz, lim int)
RETURNS TABLE (issue_id uuid, repo_id uuid, owner text, repo text, number bigint, uppers bigint[],
               merged_by uuid, login text, kind text, enterprise_id uuid, on_behalf_of uuid, on_behalf_login text,
               gitdb_user text, merger_live boolean, attempts int)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY
  WITH due AS (
    SELECT x.issue_id FROM pull_restacks x WHERE x.next_attempt_at <= now_at
    ORDER BY x.next_attempt_at LIMIT lim FOR UPDATE SKIP LOCKED
  ), claimed AS (
    UPDATE pull_restacks x SET next_attempt_at = now_at + interval '1 minute'
    FROM due WHERE x.issue_id = due.issue_id RETURNING x.*
  )
  SELECT c.issue_id, c.repo_id, o.login, r.name, i.number,
    ARRAY(SELECT ui.number FROM pulls u JOIN issues ui ON ui.id = u.issue_id
          WHERE u.repo_id = c.repo_id AND u.base_ref = p.head_ref AND u.merged_at IS NULL
            AND ui.state = 'open' AND ui.deleted_at IS NULL ORDER BY ui.number),
    p.merged_by, coalesce(m.login, ''), coalesce(m.kind, ''), m.enterprise_id, m.on_behalf_of, coalesce(h.login, ''),
    CASE WHEN m.kind = 'agent' THEN CASE WHEN h.gitdb_id IS NOT NULL THEN lower(h.login) ELSE '' END
         WHEN m.gitdb_id IS NOT NULL THEN lower(m.login) ELSE '' END,
    m.id IS NOT NULL AND m.deleted_at IS NULL AND r.deleted_at IS NULL,
    c.attempts
  FROM claimed c
  JOIN pulls p ON p.issue_id = c.issue_id JOIN issues i ON i.id = c.issue_id
  JOIN repos r ON r.id = c.repo_id JOIN orgs o ON o.id = r.org_id
  LEFT JOIN principals m ON m.id = p.merged_by LEFT JOIN principals h ON h.id = m.on_behalf_of;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION hagane_restack_done(issue uuid) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  DELETE FROM pull_restacks WHERE issue_id = issue;
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION hagane_restack_retry(issue uuid, err text, next_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  UPDATE pull_restacks SET attempts = attempts + 1, last_error = left(err, 1000), next_attempt_at = next_at
  WHERE issue_id = issue;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_restack_due(timestamptz, int), hagane_restack_done(uuid),
  hagane_restack_retry(uuid, text, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_restack_due(timestamptz, int), hagane_restack_done(uuid),
  hagane_restack_retry(uuid, text, timestamptz) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_restack_retry(uuid, text, timestamptz);
DROP FUNCTION hagane_restack_done(uuid);
DROP FUNCTION hagane_restack_due(timestamptz, int);
DROP TRIGGER pulls_restack ON pulls;
DROP FUNCTION hagane_pull_restack_queue();
DROP TABLE pull_restacks;
