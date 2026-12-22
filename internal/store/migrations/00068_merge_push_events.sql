-- +goose Up
-- Merges run push workflows (S4 A8 fix). Hagane merges as itself (gitdb
-- would refuse the pull_request rule's branch to the merger), so the
-- push event of a merge has no actor, and the trigger worker ran nothing
-- for it: no on: push on the base, no schedules rebuilt. A merge's
-- pull.merged event, written in the merge's own transaction, now carries
-- the push it made ({ref, before, after}), which the trigger worker runs
-- as a push by the merger (for a merge queue's batch, by whoever enqueued
-- its last entry). mergePull's event gets it in Go; the queue's here.

-- +goose StatementBegin
CREATE OR REPLACE FUNCTION hagane_queue_land(batch uuid, landed uuid[], now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE e merge_queue_entries; b merge_queue_batches; p pulls; n bigint; last bigint;
BEGIN
  PERFORM hagane_worker_only();
  UPDATE merge_queue_batches SET state = 'landed', updated_at = now_at WHERE id = batch RETURNING * INTO b;
  SELECT max(x.pos) INTO last FROM merge_queue_entries x WHERE x.id = ANY(landed) AND x.batch_id = batch;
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
        'base', jsonb_build_object('ref', p.base_ref, 'sha', b.base_sha)), 'merge_queue', true, 'sha', e.candidate_sha)
        -- The batch's one ref move, base to its last candidate, on its last
        -- entry: the push this landing is, for whoever enqueued that.
        || CASE WHEN e.pos = last THEN jsonb_build_object('push', jsonb_build_object('ref', 'refs/heads/' || p.base_ref,
             'before', b.base_sha, 'after', e.candidate_sha)) ELSE '{}'::jsonb END, now_at);
    DELETE FROM pull_auto_merges WHERE issue_id = e.issue_id;
    PERFORM hagane_worker_audit(e.repo_id, 'pull.merged', 'mergeQueue', e.enqueued_by, 'pull:' || e.issue_id,
      jsonb_build_object('number', n, 'sha', e.candidate_sha, 'method', e.method, 'base', e.base_ref, 'head_sha', e.head_sha,
        'merge_queue', true, 'batch', batch), now_at);
  END LOOP;
END $$;
-- +goose StatementEnd

-- +goose Down
-- +goose StatementBegin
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
