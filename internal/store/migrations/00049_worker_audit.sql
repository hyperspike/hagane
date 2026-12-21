-- +goose Up
-- Merges no request makes are audited too: a merge queue's landing (by
-- whoever queued each pull request, operation mergeQueue) and a head that
-- reached its base outside Hagane (by the pusher, operation push). Each
-- record is written in the same transaction as the merge it records, as
-- a request's is. A worker's actor with no principal is Hagane itself.
-- +goose StatementBegin
CREATE FUNCTION hagane_worker_audit(rid uuid, ev text, op text, actor uuid, res text, detail_ jsonb, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  INSERT INTO audit_log (enterprise_id, org_id, at, event, operation, actor_id, actor_login, actor_kind, on_behalf_of, on_behalf_login,
    resource, detail)
  SELECT r.enterprise_id, r.org_id, now_at, ev, op, p.id, coalesce(p.login, 'hagane'), coalesce(p.kind, 'bot'), p.on_behalf_of,
    coalesce(h.login, ''), res, coalesce(detail_, '{}')
  FROM repos r LEFT JOIN principals p ON p.id = actor LEFT JOIN principals h ON h.id = p.on_behalf_of
  WHERE r.id = rid;
END $$;

CREATE OR REPLACE FUNCTION hagane_pull_merged_outside(issue uuid, sha text, actor uuid, payload_ jsonb, now_at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE p pulls; behalf uuid;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO p FROM pulls WHERE issue_id = issue FOR UPDATE;
  IF NOT FOUND OR p.merged_at IS NOT NULL THEN RETURN false; END IF;
  UPDATE pulls SET merged_at = now_at, merged_by = actor, merge_commit_sha = sha, base_sha = sha WHERE issue_id = issue;
  UPDATE issues SET state = 'closed', state_reason = 'completed', closed_at = now_at, closed_by = actor, updated_at = now_at
  WHERE id = issue AND state = 'open';
  SELECT on_behalf_of INTO behalf FROM principals WHERE id = actor;
  INSERT INTO issue_events (issue_id, repo_id, kind, actor_id, on_behalf_of, data, at)
  VALUES (issue, p.repo_id, 'merged', actor, behalf, jsonb_build_object('sha', sha, 'base', p.base_ref, 'outside', true), now_at);
  PERFORM hagane_push_event(p.repo_id, 'pull.merged', 'repo.pulls.read', actor, payload_, now_at);
  PERFORM hagane_worker_audit(p.repo_id, 'pull.merged', 'push', actor, 'pull:' || issue,
    jsonb_build_object('number', (SELECT number FROM issues WHERE id = issue), 'sha', sha, 'base', p.base_ref, 'outside', true), now_at);
  RETURN true;
END $$;

CREATE OR REPLACE FUNCTION hagane_queue_land(batch uuid, landed uuid[], now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE e merge_queue_entries; b merge_queue_batches; p pulls; n bigint;
BEGIN
  PERFORM hagane_worker_only();
  UPDATE merge_queue_batches SET state = 'landed', updated_at = now_at WHERE id = batch RETURNING * INTO b;
  FOR e IN SELECT * FROM merge_queue_entries WHERE id = ANY(landed) AND batch_id = batch ORDER BY pos LOOP
    UPDATE merge_queue_entries SET state = 'merged', updated_at = now_at WHERE id = e.id;
    SELECT * INTO p FROM pulls WHERE issue_id = e.issue_id;
    UPDATE pulls SET merged_at = now_at, merged_by = e.enqueued_by, merge_commit_sha = e.candidate_sha, merge_method = e.method,
      head_sha = e.head_sha, base_sha = b.base_sha WHERE issue_id = e.issue_id;
    UPDATE issues SET state = 'closed', state_reason = 'completed', closed_at = now_at, closed_by = e.enqueued_by, updated_at = now_at
    WHERE id = e.issue_id RETURNING number INTO n;
    INSERT INTO issue_events (issue_id, repo_id, kind, actor_id, data, at)
    VALUES (e.issue_id, e.repo_id, 'merged', e.enqueued_by,
      jsonb_build_object('sha', e.candidate_sha, 'method', e.method, 'base', e.base_ref, 'merge_queue', true), now_at);
    PERFORM hagane_push_event(e.repo_id, 'pull.merged', 'repo.pulls.read', e.enqueued_by,
      jsonb_build_object('pull', jsonb_build_object('number', n, 'head', jsonb_build_object('ref', p.head_ref, 'sha', e.head_sha),
        'base', jsonb_build_object('ref', p.base_ref, 'sha', b.base_sha)), 'merge_queue', true, 'sha', e.candidate_sha), now_at);
    DELETE FROM pull_auto_merges WHERE issue_id = e.issue_id;
    PERFORM hagane_worker_audit(e.repo_id, 'pull.merged', 'mergeQueue', e.enqueued_by, 'pull:' || e.issue_id,
      jsonb_build_object('number', n, 'sha', e.candidate_sha, 'method', e.method, 'base', e.base_ref, 'head_sha', e.head_sha,
        'merge_queue', true, 'batch', batch), now_at);
  END LOOP;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION hagane_worker_audit(uuid, text, text, uuid, text, jsonb, timestamptz) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_worker_audit(uuid, text, text, uuid, text, jsonb, timestamptz) TO hagane_app;

-- +goose Down
-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_pull_merged_outside(issue uuid, sha text, actor uuid, payload_ jsonb, now_at timestamptz) RETURNS boolean
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE p pulls; behalf uuid;
BEGIN
  PERFORM hagane_worker_only();
  SELECT * INTO p FROM pulls WHERE issue_id = issue FOR UPDATE;
  IF NOT FOUND OR p.merged_at IS NOT NULL THEN RETURN false; END IF;
  UPDATE pulls SET merged_at = now_at, merged_by = actor, merge_commit_sha = sha, base_sha = sha WHERE issue_id = issue;
  UPDATE issues SET state = 'closed', state_reason = 'completed', closed_at = now_at, closed_by = actor, updated_at = now_at
  WHERE id = issue AND state = 'open';
  SELECT on_behalf_of INTO behalf FROM principals WHERE id = actor;
  INSERT INTO issue_events (issue_id, repo_id, kind, actor_id, on_behalf_of, data, at)
  VALUES (issue, p.repo_id, 'merged', actor, behalf, jsonb_build_object('sha', sha, 'base', p.base_ref, 'outside', true), now_at);
  PERFORM hagane_push_event(p.repo_id, 'pull.merged', 'repo.pulls.read', actor, payload_, now_at);
  RETURN true;
END $$;

CREATE OR REPLACE FUNCTION hagane_queue_land(batch uuid, landed uuid[], now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE e merge_queue_entries; b merge_queue_batches; p pulls; n bigint;
BEGIN
  PERFORM hagane_worker_only();
  UPDATE merge_queue_batches SET state = 'landed', updated_at = now_at WHERE id = batch RETURNING * INTO b;
  FOR e IN SELECT * FROM merge_queue_entries WHERE id = ANY(landed) AND batch_id = batch ORDER BY pos LOOP
    UPDATE merge_queue_entries SET state = 'merged', updated_at = now_at WHERE id = e.id;
    SELECT * INTO p FROM pulls WHERE issue_id = e.issue_id;
    UPDATE pulls SET merged_at = now_at, merged_by = e.enqueued_by, merge_commit_sha = e.candidate_sha, merge_method = e.method,
      head_sha = e.head_sha, base_sha = b.base_sha WHERE issue_id = e.issue_id;
    UPDATE issues SET state = 'closed', state_reason = 'completed', closed_at = now_at, closed_by = e.enqueued_by, updated_at = now_at
    WHERE id = e.issue_id RETURNING number INTO n;
    INSERT INTO issue_events (issue_id, repo_id, kind, actor_id, data, at)
    VALUES (e.issue_id, e.repo_id, 'merged', e.enqueued_by,
      jsonb_build_object('sha', e.candidate_sha, 'method', e.method, 'base', e.base_ref, 'merge_queue', true), now_at);
    PERFORM hagane_push_event(e.repo_id, 'pull.merged', 'repo.pulls.read', e.enqueued_by,
      jsonb_build_object('pull', jsonb_build_object('number', n, 'head', jsonb_build_object('ref', p.head_ref, 'sha', e.head_sha),
        'base', jsonb_build_object('ref', p.base_ref, 'sha', b.base_sha)), 'merge_queue', true, 'sha', e.candidate_sha), now_at);
    DELETE FROM pull_auto_merges WHERE issue_id = e.issue_id;
  END LOOP;
END $$;
-- +goose StatementEnd
DROP FUNCTION hagane_worker_audit(uuid, text, text, uuid, text, jsonb, timestamptz);
