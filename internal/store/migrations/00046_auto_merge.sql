-- +goose Up
-- Auto-merge (internal/server/automerge.go): someone who may merge a pull
-- request asks Hagane to merge it once nothing blocks it. A worker then
-- merges it as them, through the same checks a mergePull request has
-- (authorize, the rules, audit, the outbox), when its head's checks and
-- reviews allow. Writes that may unblock a pull request (a status, a
-- review, a push) nudge it to be tried now; otherwise tries back off.
CREATE TABLE pull_auto_merges (
  issue_id        uuid PRIMARY KEY REFERENCES issues(id) ON DELETE CASCADE,
  repo_id         uuid NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
  enabled_by      uuid NOT NULL REFERENCES principals(id) ON DELETE CASCADE,
  -- The credential it was enabled with: a token narrows the merge as it
  -- narrowed the request, and its end ends auto-merge. A session doesn't
  -- narrow, so the merge has the user's own permissions then.
  credential_id   uuid,
  credential_kind text NOT NULL CHECK (credential_kind IN ('token', 'session', 'svid')),
  method          text NOT NULL CHECK (method IN ('merge', 'squash', 'rebase', 'fast_forward')),
  commit_title    text NOT NULL DEFAULT '',
  commit_message  text NOT NULL DEFAULT '',
  enabled_at      timestamptz NOT NULL,
  next_attempt_at timestamptz NOT NULL,
  attempts        int NOT NULL DEFAULT 0,
  last_error      text NOT NULL DEFAULT ''
);
CREATE INDEX pull_auto_merges_due ON pull_auto_merges (next_attempt_at);
CREATE INDEX pull_auto_merges_repo ON pull_auto_merges (repo_id);

ALTER TABLE pull_auto_merges ENABLE ROW LEVEL SECURITY;
CREATE POLICY pull_auto_merges_read ON pull_auto_merges FOR SELECT TO hagane_app
  USING ('repo.pulls.read' = ANY(hagane_request_repo_perms(repo_id)));
CREATE POLICY pull_auto_merges_write ON pull_auto_merges FOR ALL TO hagane_app
  USING ('repo.pulls.merge' = ANY(hagane_request_repo_perms(repo_id)))
  WITH CHECK ('repo.pulls.merge' = ANY(hagane_request_repo_perms(repo_id))
    AND EXISTS (SELECT 1 FROM issues i WHERE i.id = issue_id AND i.repo_id = pull_auto_merges.repo_id));
GRANT SELECT, INSERT, UPDATE, DELETE ON pull_auto_merges TO hagane_app;

-- +goose StatementBegin
-- The auto-merges due, claimed for a minute (so another instance skips
-- them), with who enabled them and whether that still stands.
CREATE FUNCTION hagane_auto_merge_due(now_at timestamptz, lim int)
RETURNS TABLE (issue_id uuid, repo_id uuid, owner text, repo text, number bigint, open boolean,
               enabled_by uuid, login text, kind text, enterprise_id uuid, on_behalf_of uuid, on_behalf_login text,
               gitdb_user text, credential_id uuid, credential_live boolean,
               method text, commit_title text, commit_message text, attempts int)
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY
  WITH due AS (
    SELECT a.issue_id FROM pull_auto_merges a WHERE a.next_attempt_at <= now_at
    ORDER BY a.next_attempt_at LIMIT lim FOR UPDATE SKIP LOCKED
  ), claimed AS (
    UPDATE pull_auto_merges a SET next_attempt_at = now_at + interval '1 minute'
    FROM due WHERE a.issue_id = due.issue_id RETURNING a.*
  )
  SELECT c.issue_id, c.repo_id, o.login, r.name, i.number,
    i.state = 'open' AND p.merged_at IS NULL AND i.deleted_at IS NULL AND r.deleted_at IS NULL,
    c.enabled_by, u.login, u.kind, u.enterprise_id, u.on_behalf_of, coalesce(h.login, ''),
    CASE WHEN u.kind = 'agent' THEN CASE WHEN h.gitdb_id IS NOT NULL THEN lower(h.login) ELSE '' END
         WHEN u.gitdb_id IS NOT NULL THEN lower(u.login) ELSE '' END,
    CASE WHEN c.credential_kind = 'session' THEN NULL ELSE c.credential_id END,
    u.deleted_at IS NULL AND (c.credential_kind = 'session' OR EXISTS (
      SELECT 1 FROM credentials k WHERE k.id = c.credential_id AND k.principal_id = c.enabled_by
        AND k.revoked_at IS NULL AND (k.expires_at IS NULL OR k.expires_at > now_at))),
    c.method, c.commit_title, c.commit_message, c.attempts
  FROM claimed c
  JOIN issues i ON i.id = c.issue_id JOIN pulls p ON p.issue_id = c.issue_id
  JOIN repos r ON r.id = c.repo_id JOIN orgs o ON o.id = r.org_id
  JOIN principals u ON u.id = c.enabled_by LEFT JOIN principals h ON h.id = u.on_behalf_of;
END $$;

-- A try that didn't merge: try again at next_at.
CREATE FUNCTION hagane_auto_merge_retry(issue uuid, err text, next_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  UPDATE pull_auto_merges SET attempts = attempts + 1, last_error = left(err, 1024), next_attempt_at = next_at
  WHERE issue_id = issue;
END $$;

-- Auto-merge that can't go on (closed, or its enabler can no longer merge):
-- gone, with a timeline entry and pull.automerge.disabled while the pull
-- request is open.
CREATE FUNCTION hagane_auto_merge_cancel(issue uuid, reason text, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE a pull_auto_merges; i issues;
BEGIN
  PERFORM hagane_worker_only();
  DELETE FROM pull_auto_merges WHERE issue_id = issue RETURNING * INTO a;
  IF NOT FOUND THEN RETURN; END IF;
  SELECT * INTO i FROM issues WHERE id = issue AND state = 'open' AND deleted_at IS NULL;
  IF NOT FOUND THEN RETURN; END IF;
  INSERT INTO issue_events (issue_id, repo_id, kind, actor_id, data, at)
  VALUES (issue, a.repo_id, 'auto_merge_disabled', NULL, jsonb_build_object('reason', reason), now_at);
  PERFORM hagane_push_event(a.repo_id, 'pull.automerge.disabled', 'repo.pulls.read', NULL,
    jsonb_build_object('pull', jsonb_build_object('number', i.number), 'reason', reason), now_at);
END $$;

-- Something that may unblock the repo's pull requests with head sha (all
-- of them with none) happened: try their auto-merges now. Only when: for
-- the worker, or a caller who can see the repo.
CREATE FUNCTION hagane_auto_merge_nudge(rid uuid, sha text, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  IF hagane_current_principal() IS NOT NULL AND cardinality(hagane_request_repo_perms(rid)) = 0 THEN
    RETURN;
  END IF;
  UPDATE pull_auto_merges a SET next_attempt_at = now_at
  FROM pulls p WHERE p.issue_id = a.issue_id AND a.repo_id = rid AND a.next_attempt_at > now_at
    AND (sha IS NULL OR p.head_sha = sha);
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_auto_merge_due(timestamptz, int), hagane_auto_merge_retry(uuid, text, timestamptz),
  hagane_auto_merge_cancel(uuid, text, timestamptz), hagane_auto_merge_nudge(uuid, text, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_auto_merge_due(timestamptz, int), hagane_auto_merge_retry(uuid, text, timestamptz),
  hagane_auto_merge_cancel(uuid, text, timestamptz), hagane_auto_merge_nudge(uuid, text, timestamptz) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_auto_merge_nudge(uuid, text, timestamptz);
DROP FUNCTION hagane_auto_merge_cancel(uuid, text, timestamptz);
DROP FUNCTION hagane_auto_merge_retry(uuid, text, timestamptz);
DROP FUNCTION hagane_auto_merge_due(timestamptz, int);
DROP TABLE pull_auto_merges;
