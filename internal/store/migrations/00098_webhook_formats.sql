-- +goose Up
-- Webhook payload formats: a hook sends Hagane's own events (00038), or
-- the same events as GitHub's or Gitea's webhooks, for the tools that read
-- those (Argo CD, Woodpecker, Renovate). internal/webhook/compat.go
-- translates them.
ALTER TABLE webhooks ADD COLUMN format text NOT NULL DEFAULT 'hagane' CHECK (format IN ('hagane', 'github', 'gitea'));

-- Whether format fmt has an equivalent of event type typ; events without
-- one aren't delivered. compat.go's Translates is the same list (a test
-- compares them).
-- +goose StatementBegin
CREATE FUNCTION hagane_webhook_translates(fmt text, typ text) RETURNS boolean
LANGUAGE sql IMMUTABLE AS $$
  SELECT fmt = 'hagane'
    OR typ IN (
      'push.created', 'push.updated', 'push.deleted', 'pull.opened', 'pull.edited', 'pull.closed', 'pull.reopened',
      'pull.merged', 'pull.synchronize', 'pull.converted_to_draft', 'pull.ready_for_review',
      'pull.review_requested', 'pull.review_request_removed', 'issue.opened', 'issue.edited', 'issue.closed',
      'issue.reopened', 'issue.deleted', 'issue.labeled', 'issue.unlabeled', 'issue.assigned', 'issue.unassigned',
      'issue.milestoned', 'issue.demilestoned', 'issue_comment.created', 'issue_comment.edited',
      'issue_comment.deleted', 'pull_review.submitted', 'status.created', 'merge_group.checks_requested',
      'workflow_run.requested', 'workflow_run.in_progress', 'workflow_run.completed', 'workflow_job.waiting',
      'workflow_job.queued', 'workflow_job.in_progress', 'workflow_job.completed')
    OR fmt = 'github' AND typ IN (
      'pull.enqueued', 'pull.dequeued', 'pull.automerge.enabled', 'pull.automerge.disabled', 'issue.locked',
      'issue.unlocked', 'pull_review.dismissed', 'pull_review_comment.created', 'pull_review_comment.edited',
      'pull_review_comment.deleted')
$$;

CREATE OR REPLACE FUNCTION hagane_webhook_fanout(lim int, now_at timestamptz) RETURNS int
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  f record;
  upto bigint;
  made int := 0;
  n int;
BEGIN
  IF hagane_current_principal() IS NOT NULL THEN
    RETURN 0; -- the worker's, never a request's
  END IF;
  FOR f IN SELECT * FROM webhook_fanout LOOP
    IF NOT pg_try_advisory_xact_lock(hashtextextended('hagane_webhook_fanout:' || f.enterprise_id::text, 0)) THEN
      CONTINUE;
    END IF;
    SELECT max(seq) INTO upto FROM (SELECT seq FROM events WHERE enterprise_id = f.enterprise_id AND seq > f.seq
      ORDER BY seq LIMIT lim) s;
    IF upto IS NULL THEN
      CONTINUE;
    END IF;
    INSERT INTO webhook_deliveries (webhook_id, enterprise_id, event_seq, event_id, event_type, next_attempt_at, created_at)
    SELECT h.id, e.enterprise_id, e.seq, e.id, e.type, now_at, now_at
    FROM events e
    JOIN webhooks h ON h.enterprise_id = e.enterprise_id AND h.active AND e.seq > h.from_seq
      AND (h.repo_id = e.repo_id OR (h.org_id IS NOT NULL AND h.org_id = e.org_id))
    WHERE e.enterprise_id = f.enterprise_id AND e.seq > f.seq AND e.seq <= upto
      AND hagane_event_matches(e.type, h.events) AND hagane_webhook_translates(h.format, e.type)
      AND h.created_by IS NOT NULL AND e.repo_id IS NOT NULL
      AND e.perm = ANY(hagane_effective_repo_perms(h.created_by, NULL, e.repo_id))
    ON CONFLICT (webhook_id, event_id) DO NOTHING;
    GET DIAGNOSTICS n = ROW_COUNT;
    made := made + n;
    UPDATE webhook_fanout SET seq = upto WHERE enterprise_id = f.enterprise_id;
  END LOOP;
  RETURN made;
END $$;

DROP FUNCTION hagane_webhook_due(int, timestamptz, interval);
CREATE FUNCTION hagane_webhook_due(lim int, now_at timestamptz, lease interval)
RETURNS TABLE (id uuid, webhook_id uuid, attempts int, url text, secret text, event_id uuid, seq bigint, type text,
  event_at timestamptz, actor_login text, actor_kind text, on_behalf_login text, repo_id uuid, repo_full_name text, payload jsonb, format text)
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH due AS (
    SELECT d.id FROM webhook_deliveries d JOIN webhooks h ON h.id = d.webhook_id AND h.active AND h.created_by IS NOT NULL
    WHERE hagane_current_principal() IS NULL AND d.state = 'pending' AND d.next_attempt_at <= now_at
    ORDER BY d.next_attempt_at, d.event_seq LIMIT lim
    FOR UPDATE OF d SKIP LOCKED
  ), claimed AS (
    UPDATE webhook_deliveries d SET next_attempt_at = now_at + lease FROM due WHERE d.id = due.id
    RETURNING d.id, d.webhook_id, d.attempts, d.enterprise_id, d.event_seq
  )
  SELECT c.id, c.webhook_id, c.attempts, h.url, h.secret, e.id, e.seq, e.type, e.at, e.actor_login, e.actor_kind,
    e.on_behalf_login, e.repo_id, coalesce(o.login || '/' || r.name, ''), e.payload, h.format
  FROM claimed c
  JOIN webhooks h ON h.id = c.webhook_id
  JOIN events e ON e.enterprise_id = c.enterprise_id AND e.seq = c.event_seq
  LEFT JOIN repos r ON r.id = e.repo_id
  LEFT JOIN orgs o ON o.id = r.org_id
  ORDER BY e.seq
$$;

-- What translating a delivery needs beyond its event's payload: its repo
-- and owner and, for an event about an issue or a pull request, that as it
-- is now, in the API's field names. NULL when the hook's creator may no
-- longer read the event; pull is null when they may not read pull
-- requests, and head_repo when they may not read the fork.
CREATE FUNCTION hagane_webhook_repo_json(rid uuid) RETURNS jsonb
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT jsonb_build_object('id', r.id, 'name', r.name, 'description', r.description, 'visibility', r.visibility,
    'default_branch', r.default_branch, 'archived', r.archived, 'fork', r.fork_of IS NOT NULL,
    'created_at', r.created_at, 'updated_at', r.updated_at,
    'owner', jsonb_build_object('login', o.login, 'name', o.name, 'user', o.personal_principal_id IS NOT NULL))
  FROM repos r JOIN orgs o ON o.id = r.org_id WHERE r.id = rid
$$;

CREATE FUNCTION hagane_webhook_person_json(pid uuid) RETURNS jsonb
LANGUAGE sql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  SELECT jsonb_build_object('login', p.login, 'kind', p.kind, 'display_name', p.display_name) FROM principals p WHERE p.id = pid
$$;

CREATE FUNCTION hagane_webhook_context(did uuid) RETURNS jsonb
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  e events; by_ uuid; perms text[]; num bigint; i issues; p pulls; head uuid;
  out_ jsonb;
BEGIN
  PERFORM hagane_worker_only();
  SELECT ev.* INTO e FROM webhook_deliveries d JOIN events ev ON ev.enterprise_id = d.enterprise_id AND ev.seq = d.event_seq WHERE d.id = did;
  SELECT h.created_by INTO by_ FROM webhook_deliveries d JOIN webhooks h ON h.id = d.webhook_id WHERE d.id = did;
  IF by_ IS NULL OR e.repo_id IS NULL THEN
    RETURN NULL;
  END IF;
  perms := hagane_effective_repo_perms(by_, NULL, e.repo_id);
  IF NOT e.perm = ANY(perms) THEN
    RETURN NULL;
  END IF;
  out_ := jsonb_build_object('repo', hagane_webhook_repo_json(e.repo_id));
  num := coalesce(e.payload #>> '{issue,number}', e.payload #>> '{pull,number}')::bigint;
  IF num IS NULL THEN
    RETURN out_;
  END IF;
  SELECT * INTO i FROM issues WHERE repo_id = e.repo_id AND number = num;
  IF NOT FOUND THEN
    RETURN out_;
  END IF;
  out_ := out_ || jsonb_build_object('is_pull', i.kind = 'pull', 'issue', jsonb_strip_nulls(jsonb_build_object(
    'id', i.id, 'number', i.number, 'title', i.title, 'body', i.body, 'state', i.state, 'state_reason', i.state_reason,
    'locked', i.locked_at IS NOT NULL, 'lock_reason', i.lock_reason, 'comments', i.comments,
    'created_at', i.created_at, 'updated_at', i.updated_at, 'closed_at', i.closed_at,
    'author', hagane_webhook_person_json(i.author_id), 'closed_by', hagane_webhook_person_json(i.closed_by),
    'assignees', (SELECT coalesce(jsonb_agg(hagane_webhook_person_json(a.principal_id)), '[]') FROM issue_assignees a WHERE a.issue_id = i.id),
    'labels', (SELECT coalesce(jsonb_agg(jsonb_build_object('id', l.id, 'name', l.name, 'color', l.color, 'description', l.description)
        ORDER BY l.name), '[]') FROM issue_labels il JOIN labels l ON l.id = il.label_id WHERE il.issue_id = i.id),
    'milestone', (SELECT jsonb_build_object('id', m.id, 'title', m.title, 'description', m.description, 'state', m.state,
        'due_on', m.due_on, 'closed_at', m.closed_at, 'created_at', m.created_at, 'updated_at', m.updated_at)
      FROM milestones m WHERE m.id = i.milestone_id))));
  SELECT * INTO p FROM pulls WHERE issue_id = i.id;
  IF NOT FOUND OR NOT 'repo.pulls.read' = ANY(perms) THEN
    RETURN out_;
  END IF;
  head := CASE WHEN p.cross_repo THEN p.head_repo_id END;
  RETURN out_ || jsonb_build_object('pull', jsonb_strip_nulls(jsonb_build_object(
      'number', i.number, 'draft', p.draft, 'merged', p.merged_at IS NOT NULL, 'merged_at', p.merged_at,
      'merged_by', hagane_webhook_person_json(p.merged_by), 'merge_commit_sha', p.merge_commit_sha,
      'head', jsonb_build_object('ref', p.head_ref, 'sha', p.head_sha, 'cross_repo', p.cross_repo),
      'base', jsonb_build_object('ref', p.base_ref, 'sha', p.base_sha),
      'requested_reviewers', (SELECT coalesce(jsonb_agg(hagane_webhook_person_json(q.principal_id)), '[]')
        FROM pull_review_requests q WHERE q.issue_id = i.id))),
    'head_repo', CASE WHEN head IS NOT NULL AND cardinality(hagane_effective_repo_perms(by_, NULL, head)) > 0
      THEN hagane_webhook_repo_json(head) END);
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_webhook_due(int, timestamptz, interval), hagane_webhook_repo_json(uuid),
  hagane_webhook_person_json(uuid), hagane_webhook_context(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_webhook_due(int, timestamptz, interval), hagane_webhook_context(uuid) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_webhook_context(uuid);
DROP FUNCTION hagane_webhook_person_json(uuid);
DROP FUNCTION hagane_webhook_repo_json(uuid);
DROP FUNCTION hagane_webhook_due(int, timestamptz, interval);
-- +goose StatementBegin
CREATE FUNCTION hagane_webhook_due(lim int, now_at timestamptz, lease interval)
RETURNS TABLE (id uuid, webhook_id uuid, attempts int, url text, secret text, event_id uuid, seq bigint, type text,
  event_at timestamptz, actor_login text, actor_kind text, on_behalf_login text, repo_id uuid, repo_full_name text, payload jsonb)
LANGUAGE sql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
  WITH due AS (
    SELECT d.id FROM webhook_deliveries d JOIN webhooks h ON h.id = d.webhook_id AND h.active AND h.created_by IS NOT NULL
    WHERE hagane_current_principal() IS NULL AND d.state = 'pending' AND d.next_attempt_at <= now_at
    ORDER BY d.next_attempt_at, d.event_seq LIMIT lim
    FOR UPDATE OF d SKIP LOCKED
  ), claimed AS (
    UPDATE webhook_deliveries d SET next_attempt_at = now_at + lease FROM due WHERE d.id = due.id
    RETURNING d.id, d.webhook_id, d.attempts, d.enterprise_id, d.event_seq
  )
  SELECT c.id, c.webhook_id, c.attempts, h.url, h.secret, e.id, e.seq, e.type, e.at, e.actor_login, e.actor_kind,
    e.on_behalf_login, e.repo_id, coalesce(o.login || '/' || r.name, ''), e.payload
  FROM claimed c
  JOIN webhooks h ON h.id = c.webhook_id
  JOIN events e ON e.enterprise_id = c.enterprise_id AND e.seq = c.event_seq
  LEFT JOIN repos r ON r.id = e.repo_id
  LEFT JOIN orgs o ON o.id = r.org_id
  ORDER BY e.seq
$$;

CREATE OR REPLACE FUNCTION hagane_webhook_fanout(lim int, now_at timestamptz) RETURNS int
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE
  f record;
  upto bigint;
  made int := 0;
  n int;
BEGIN
  IF hagane_current_principal() IS NOT NULL THEN
    RETURN 0; -- the worker's, never a request's
  END IF;
  FOR f IN SELECT * FROM webhook_fanout LOOP
    IF NOT pg_try_advisory_xact_lock(hashtextextended('hagane_webhook_fanout:' || f.enterprise_id::text, 0)) THEN
      CONTINUE;
    END IF;
    SELECT max(seq) INTO upto FROM (SELECT seq FROM events WHERE enterprise_id = f.enterprise_id AND seq > f.seq
      ORDER BY seq LIMIT lim) s;
    IF upto IS NULL THEN
      CONTINUE;
    END IF;
    INSERT INTO webhook_deliveries (webhook_id, enterprise_id, event_seq, event_id, event_type, next_attempt_at, created_at)
    SELECT h.id, e.enterprise_id, e.seq, e.id, e.type, now_at, now_at
    FROM events e
    JOIN webhooks h ON h.enterprise_id = e.enterprise_id AND h.active AND e.seq > h.from_seq
      AND (h.repo_id = e.repo_id OR (h.org_id IS NOT NULL AND h.org_id = e.org_id))
    WHERE e.enterprise_id = f.enterprise_id AND e.seq > f.seq AND e.seq <= upto
      AND hagane_event_matches(e.type, h.events)
      AND h.created_by IS NOT NULL AND e.repo_id IS NOT NULL
      AND e.perm = ANY(hagane_effective_repo_perms(h.created_by, NULL, e.repo_id))
    ON CONFLICT (webhook_id, event_id) DO NOTHING;
    GET DIAGNOSTICS n = ROW_COUNT;
    made := made + n;
    UPDATE webhook_fanout SET seq = upto WHERE enterprise_id = f.enterprise_id;
  END LOOP;
  RETURN made;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_webhook_due(int, timestamptz, interval) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_webhook_due(int, timestamptz, interval) TO hagane_app;
DROP FUNCTION hagane_webhook_translates(text, text);
ALTER TABLE webhooks DROP COLUMN format;
