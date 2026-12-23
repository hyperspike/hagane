-- +goose Up
-- Workflows run for merge groups. A merge queue's batch writes
-- merge_group.checks_requested (00047), from Hagane itself; the trigger
-- worker now runs the merge_group workflows on each of its candidates,
-- for whoever queued them, and the queue waits for the base's required
-- workflows there too.

-- +goose StatementBegin
-- The candidates among shas still being tested for branch base of repo
-- rid, in queue order, and who each one's runs are for. A candidate holds
-- every entry up to its own, so a bot's or agent's among them makes the
-- run theirs (agent trust): a person queued behind one doesn't vouch for
-- it. A batch that has ended has none: nothing waits for its checks.
CREATE FUNCTION hagane_actions_merge_group(rid uuid, base text, shas text[])
RETURNS TABLE (number bigint, sha text, ref text, actor_id uuid, actor_kind text)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY
  WITH es AS (
    SELECT e.pos, e.id, e.issue_id, e.candidate_sha, p.id AS by_id, p.kind AS by_kind
    FROM merge_queue_entries e
    JOIN merge_queue_batches b ON b.id = e.batch_id AND b.state = 'testing'
    LEFT JOIN principals p ON p.id = e.enqueued_by
    WHERE e.repo_id = rid AND e.base_ref = base AND e.state = 'batched')
  SELECT i.number, es.candidate_sha, 'refs/merge-queue/' || base || '/' || es.id, coalesce(w.by_id, es.by_id), coalesce(w.by_kind, es.by_kind)
  FROM es JOIN issues i ON i.id = es.issue_id
  LEFT JOIN LATERAL (SELECT x.by_id, x.by_kind FROM es x WHERE x.pos <= es.pos AND x.by_kind IN ('bot', 'agent')
                     ORDER BY x.pos LIMIT 1) w ON true
  WHERE es.candidate_sha = ANY(shas) AND es.by_id IS NOT NULL
  ORDER BY es.pos;
END $$;

-- The latest merge_group run of each of workflows on each of shas:
-- hagane_actions_required_state, for the queue's worker.
CREATE FUNCTION hagane_queue_required(rid uuid, shas text[], workflows text[])
RETURNS TABLE (sha text, workflow text, status text)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT DISTINCT ON (w.sha, w.workflow) w.sha, w.workflow, w.status FROM workflow_runs w
  WHERE w.repo_id = rid AND w.sha = ANY(shas) AND w.workflow = ANY(workflows) AND w.event = 'merge_group'
  ORDER BY w.sha, w.workflow, w.number DESC;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_actions_merge_group(uuid, text, text[]), hagane_queue_required(uuid, text[], text[]) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_actions_merge_group(uuid, text, text[]), hagane_queue_required(uuid, text[], text[]) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_queue_required(uuid, text[], text[]);
DROP FUNCTION hagane_actions_merge_group(uuid, text, text[]);
