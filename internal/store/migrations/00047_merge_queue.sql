-- +goose Up
-- The merge queue (internal/server/queue.go). A branch with a merge_queue
-- rule merges pull requests in order, in batches: the worker builds a
-- batch with gitdb's SpeculativeMerge, each entry's candidate (the tip
-- with the entries up to it merged) at refs/merge-queue/<branch>/<entry>,
-- where CI reports the required statuses. The longest prefix that passed
-- lands with one fast-forward; a failed entry leaves the queue and those
-- after it are batched again. The worker works as no one, through the
-- functions below.
CREATE TABLE merge_queue_batches (
  id           uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  repo_id      uuid NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
  base_ref     text NOT NULL,
  base_sha     text NOT NULL,
  state        text NOT NULL CHECK (state IN ('testing', 'landed', 'failed')),
  refs         text[] NOT NULL DEFAULT '{}', -- the candidates' refs, until removed
  deadline     timestamptz NOT NULL,
  created_at   timestamptz NOT NULL,
  updated_at   timestamptz NOT NULL
);
CREATE UNIQUE INDEX merge_queue_batches_testing ON merge_queue_batches (repo_id, base_ref) WHERE state = 'testing';
CREATE INDEX merge_queue_batches_refs ON merge_queue_batches (repo_id) WHERE cardinality(refs) > 0 AND state <> 'testing';

CREATE TABLE merge_queue_entries (
  id            uuid PRIMARY KEY DEFAULT gen_random_uuid(),
  pos           bigint NOT NULL GENERATED ALWAYS AS IDENTITY,
  repo_id       uuid NOT NULL REFERENCES repos(id) ON DELETE CASCADE,
  issue_id      uuid NOT NULL REFERENCES issues(id) ON DELETE CASCADE,
  base_ref      text NOT NULL,
  head_sha      text NOT NULL,
  method        text NOT NULL CHECK (method IN ('merge', 'squash', 'rebase')),
  state         text NOT NULL CHECK (state IN ('queued', 'batched', 'merged', 'failed', 'removed')),
  reason        text NOT NULL DEFAULT '',
  batch_id      uuid REFERENCES merge_queue_batches(id) ON DELETE SET NULL,
  candidate_sha text NOT NULL DEFAULT '',
  enqueued_by   uuid REFERENCES principals(id) ON DELETE SET NULL,
  enqueued_at   timestamptz NOT NULL,
  updated_at    timestamptz NOT NULL
);
CREATE UNIQUE INDEX merge_queue_entries_active ON merge_queue_entries (issue_id) WHERE state IN ('queued', 'batched');
CREATE INDEX merge_queue_entries_queue ON merge_queue_entries (repo_id, base_ref, pos) WHERE state IN ('queued', 'batched');

ALTER TABLE merge_queue_batches ENABLE ROW LEVEL SECURITY;
CREATE POLICY merge_queue_batches_read ON merge_queue_batches FOR SELECT TO hagane_app
  USING ('repo.pulls.read' = ANY(hagane_request_repo_perms(repo_id)));
-- Taking an entry out of a batch ends the batch, for the worker to build again.
CREATE POLICY merge_queue_batches_fail ON merge_queue_batches FOR UPDATE TO hagane_app
  USING ('repo.pulls.merge' = ANY(hagane_request_repo_perms(repo_id)))
  WITH CHECK ('repo.pulls.merge' = ANY(hagane_request_repo_perms(repo_id)) AND state = 'failed');
GRANT SELECT, UPDATE ON merge_queue_batches TO hagane_app;

ALTER TABLE merge_queue_entries ENABLE ROW LEVEL SECURITY;
CREATE POLICY merge_queue_entries_read ON merge_queue_entries FOR SELECT TO hagane_app
  USING ('repo.pulls.read' = ANY(hagane_request_repo_perms(repo_id)));
CREATE POLICY merge_queue_entries_insert ON merge_queue_entries FOR INSERT TO hagane_app
  WITH CHECK ('repo.pulls.merge' = ANY(hagane_request_repo_perms(repo_id)) AND state = 'queued'
    AND enqueued_by = hagane_current_principal()
    AND EXISTS (SELECT 1 FROM issues i WHERE i.id = issue_id AND i.repo_id = merge_queue_entries.repo_id));
CREATE POLICY merge_queue_entries_update ON merge_queue_entries FOR UPDATE TO hagane_app
  USING ('repo.pulls.merge' = ANY(hagane_request_repo_perms(repo_id)))
  WITH CHECK ('repo.pulls.merge' = ANY(hagane_request_repo_perms(repo_id)) AND state IN ('queued', 'removed'));
GRANT SELECT, INSERT, UPDATE ON merge_queue_entries TO hagane_app;

-- +goose StatementBegin
-- Every active entry, with what the worker needs of its pull request,
-- repo and batch, in queue order.
CREATE FUNCTION hagane_queue_state()
RETURNS TABLE (entry_id uuid, repo_id uuid, owner text, repo text, gitdb_id bigint, default_branch text, base_ref text,
               state text, method text, entry_head text, candidate_sha text, batch_id uuid, batch_base text, deadline timestamptz,
               issue_id uuid, number bigint, title text, head_ref text, head_sha text, open boolean, draft boolean,
               enqueued_by uuid, enqueuer_login text)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY
  SELECT e.id, e.repo_id, o.login, r.name, r.gitdb_id, r.default_branch, e.base_ref, e.state, e.method, e.head_sha,
    e.candidate_sha, e.batch_id, coalesce(b.base_sha, ''), coalesce(b.deadline, '9999-12-31'::timestamptz),
    e.issue_id, i.number, i.title, p.head_ref, p.head_sha,
    i.state = 'open' AND p.merged_at IS NULL AND i.deleted_at IS NULL AND r.deleted_at IS NULL, p.draft,
    e.enqueued_by, coalesce(u.login, 'ghost')
  FROM merge_queue_entries e
  JOIN repos r ON r.id = e.repo_id JOIN orgs o ON o.id = r.org_id
  JOIN issues i ON i.id = e.issue_id JOIN pulls p ON p.issue_id = e.issue_id
  LEFT JOIN merge_queue_batches b ON b.id = e.batch_id
  LEFT JOIN principals u ON u.id = e.enqueued_by
  WHERE e.state IN ('queued', 'batched')
  ORDER BY e.repo_id, e.base_ref, e.pos;
END $$;

-- The latest status of each context on each of shas, in repo rid.
CREATE FUNCTION hagane_queue_statuses(rid uuid, shas text[])
RETURNS TABLE (sha text, context text, state text)
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT DISTINCT ON (s.sha, s.context) s.sha, s.context, s.state FROM commit_statuses s
  WHERE s.repo_id = rid AND s.sha = ANY(shas) ORDER BY s.sha, s.context, s.seq DESC;
END $$;

-- An entry leaves the queue (failed: its checks, a conflict; removed: its
-- pull request closed or moved), with a timeline entry and pull.dequeued.
CREATE FUNCTION hagane_queue_remove(entry uuid, state_ text, reason_ text, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE e merge_queue_entries; n bigint;
BEGIN
  PERFORM hagane_worker_only();
  UPDATE merge_queue_entries SET state = state_, reason = reason_, batch_id = NULL, updated_at = now_at
  WHERE id = entry AND state IN ('queued', 'batched') RETURNING * INTO e;
  IF NOT FOUND THEN RETURN; END IF;
  SELECT number INTO n FROM issues WHERE id = e.issue_id;
  INSERT INTO issue_events (issue_id, repo_id, kind, actor_id, data, at)
  VALUES (e.issue_id, e.repo_id, 'removed_from_merge_queue', NULL, jsonb_build_object('reason', reason_, 'base', e.base_ref), now_at);
  PERFORM hagane_push_event(e.repo_id, 'pull.dequeued', 'repo.pulls.read', NULL,
    jsonb_build_object('pull', jsonb_build_object('number', n), 'base', e.base_ref, 'reason', reason_), now_at);
END $$;

-- A batch: its entries, in order, with their candidates and refs.
-- merge_group.checks_requested tells CI what to check.
CREATE FUNCTION hagane_queue_batch(rid uuid, base text, base_sha_ text, deadline_ timestamptz, entries uuid[], candidates text[],
                                   refs_ text[], now_at timestamptz) RETURNS uuid
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
DECLARE b uuid;
BEGIN
  PERFORM hagane_worker_only();
  INSERT INTO merge_queue_batches (repo_id, base_ref, base_sha, state, refs, deadline, created_at, updated_at)
  VALUES (rid, base, base_sha_, 'testing', refs_, deadline_, now_at, now_at) RETURNING id INTO b;
  UPDATE merge_queue_entries e SET state = 'batched', batch_id = b, candidate_sha = c.sha, updated_at = now_at
  FROM unnest(entries, candidates) AS c(id, sha) WHERE e.id = c.id AND e.state = 'queued';
  PERFORM hagane_push_event(rid, 'merge_group.checks_requested', 'repo.contents.read', NULL,
    jsonb_build_object('base_ref', base, 'base_sha', base_sha_, 'head_sha', candidates[cardinality(candidates)],
      'candidates', (SELECT jsonb_agg(jsonb_build_object('pull', i.number, 'sha', c.sha, 'ref', c.ref) ORDER BY c.n)
        FROM unnest(entries, candidates, refs_) WITH ORDINALITY AS c(id, sha, ref, n)
        JOIN merge_queue_entries e ON e.id = c.id JOIN issues i ON i.id = e.issue_id)), now_at);
  RETURN b;
END $$;

-- A batch's prefix landed at the candidates given: those pull requests
-- are merged by who queued them and closed; the batch is done.
CREATE FUNCTION hagane_queue_land(batch uuid, landed uuid[], now_at timestamptz) RETURNS void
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

-- A batch that ends without landing (all of it, or what's after a
-- failure): its entries still queued go back to waiting, in order.
CREATE FUNCTION hagane_queue_end(batch uuid, now_at timestamptz) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  UPDATE merge_queue_batches SET state = 'failed', updated_at = now_at WHERE id = batch AND state = 'testing';
  UPDATE merge_queue_entries SET state = 'queued', batch_id = NULL, candidate_sha = '', updated_at = now_at
  WHERE batch_id = batch AND state = 'batched';
END $$;

-- Batches done with whose candidate refs are still to delete.
CREATE FUNCTION hagane_queue_stale_refs()
RETURNS TABLE (batch_id uuid, repo_id uuid, gitdb_id bigint, refs text[])
LANGUAGE plpgsql STABLE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  RETURN QUERY SELECT b.id, b.repo_id, r.gitdb_id, b.refs FROM merge_queue_batches b JOIN repos r ON r.id = b.repo_id
  WHERE b.state <> 'testing' AND cardinality(b.refs) > 0;
END $$;

CREATE FUNCTION hagane_queue_refs_gone(batch uuid) RETURNS void
LANGUAGE plpgsql VOLATILE SECURITY DEFINER SET search_path = public, pg_temp AS $$
BEGIN
  PERFORM hagane_worker_only();
  UPDATE merge_queue_batches SET refs = '{}' WHERE id = batch;
END $$;
-- +goose StatementEnd

REVOKE ALL ON FUNCTION hagane_queue_state(), hagane_queue_statuses(uuid, text[]),
  hagane_queue_remove(uuid, text, text, timestamptz),
  hagane_queue_batch(uuid, text, text, timestamptz, uuid[], text[], text[], timestamptz),
  hagane_queue_land(uuid, uuid[], timestamptz), hagane_queue_end(uuid, timestamptz),
  hagane_queue_stale_refs(), hagane_queue_refs_gone(uuid) FROM PUBLIC;
GRANT EXECUTE ON FUNCTION hagane_queue_state(), hagane_queue_statuses(uuid, text[]),
  hagane_queue_remove(uuid, text, text, timestamptz),
  hagane_queue_batch(uuid, text, text, timestamptz, uuid[], text[], text[], timestamptz),
  hagane_queue_land(uuid, uuid[], timestamptz), hagane_queue_end(uuid, timestamptz),
  hagane_queue_stale_refs(), hagane_queue_refs_gone(uuid) TO hagane_app;

-- +goose Down
DROP FUNCTION hagane_queue_refs_gone(uuid);
DROP FUNCTION hagane_queue_stale_refs();
DROP FUNCTION hagane_queue_end(uuid, timestamptz);
DROP FUNCTION hagane_queue_land(uuid, uuid[], timestamptz);
DROP FUNCTION hagane_queue_batch(uuid, text, text, timestamptz, uuid[], text[], text[], timestamptz);
DROP FUNCTION hagane_queue_remove(uuid, text, text, timestamptz);
DROP FUNCTION hagane_queue_statuses(uuid, text[]);
DROP FUNCTION hagane_queue_state();
DROP TABLE merge_queue_entries;
DROP TABLE merge_queue_batches;
