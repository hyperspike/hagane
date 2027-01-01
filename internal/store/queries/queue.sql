-- name: EnqueuePull :one
INSERT INTO merge_queue_entries (repo_id, issue_id, base_ref, head_sha, method, state, enqueued_by, enqueued_at, updated_at)
VALUES (sqlc.arg(repo_id), sqlc.arg(issue_id), sqlc.arg(base_ref), sqlc.arg(head_sha), sqlc.arg(method), 'queued',
  sqlc.arg(enqueued_by), sqlc.arg(at), sqlc.arg(at))
RETURNING *;

-- name: ActiveQueueEntry :one
SELECT * FROM merge_queue_entries WHERE issue_id = sqlc.arg(issue_id) AND state IN ('queued', 'batched');

-- name: ActiveQueueEntries :many
SELECT * FROM merge_queue_entries WHERE issue_id = ANY(sqlc.arg(ids)::uuid[]) AND state IN ('queued', 'batched');

-- name: QueueEntries :many
-- A branch's queue, in order.
SELECT e.*, i.number, i.title FROM merge_queue_entries e JOIN issues i ON i.id = e.issue_id
WHERE e.repo_id = sqlc.arg(repo_id) AND e.base_ref = sqlc.arg(base_ref) AND e.state IN ('queued', 'batched')
ORDER BY e.pos;

-- name: DequeuePull :one
UPDATE merge_queue_entries SET state = 'removed', reason = 'dequeued', batch_id = NULL, updated_at = sqlc.arg(at)
WHERE id = sqlc.arg(id) AND state IN ('queued', 'batched')
RETURNING *;

-- name: FailQueueBatch :exec
-- Taking an entry out ends its batch; the worker builds the rest again.
UPDATE merge_queue_batches SET state = 'failed', updated_at = sqlc.arg(at) WHERE id = sqlc.arg(id) AND state = 'testing';

-- name: RequeueBatch :exec
UPDATE merge_queue_entries SET state = 'queued', batch_id = NULL, candidate_sha = '', updated_at = sqlc.arg(at)
WHERE batch_id = sqlc.arg(batch_id) AND state = 'batched';

-- name: QueueState :many
SELECT entry_id::uuid AS entry_id, repo_id::uuid AS repo_id, owner::text AS owner, repo::text AS repo, coalesce(gitdb_id, 0)::bigint AS gitdb_id,
  default_branch::text AS default_branch, base_ref::text AS base_ref, state::text AS state, method::text AS method,
  entry_head::text AS entry_head, candidate_sha::text AS candidate_sha,
  coalesce(batch_id, '00000000-0000-0000-0000-000000000000')::uuid AS batch_id, batch_base::text AS batch_base,
  deadline::timestamptz AS deadline, issue_id::uuid AS issue_id, number::bigint AS number, title::text AS title,
  head_ref::text AS head_ref, head_sha::text AS head_sha, open::boolean AS open, draft::boolean AS draft,
  coalesce(enqueued_by, '00000000-0000-0000-0000-000000000000')::uuid AS enqueued_by, enqueuer_login::text AS enqueuer_login
FROM hagane_queue_state();

-- name: QueueStatuses :many
SELECT sha::text AS sha, context::text AS context, state::text AS state, source::text AS source, seq::bigint AS seq
FROM hagane_queue_statuses(sqlc.arg(repo_id)::uuid, sqlc.arg(shas)::text[]);

-- name: QueueRemove :exec
SELECT hagane_queue_remove(sqlc.arg(entry_id)::uuid, sqlc.arg(state)::text, sqlc.arg(reason)::text, sqlc.arg(at)::timestamptz);

-- name: QueueBatch :one
SELECT hagane_queue_batch(sqlc.arg(repo_id)::uuid, sqlc.arg(base_ref)::text, sqlc.arg(base_sha)::text,
  sqlc.arg(deadline)::timestamptz, sqlc.arg(entries)::uuid[], sqlc.arg(candidates)::text[], sqlc.arg(refs)::text[],
  sqlc.arg(at)::timestamptz)::uuid AS id;

-- name: QueueLand :exec
SELECT hagane_queue_land(sqlc.arg(batch_id)::uuid, sqlc.arg(landed)::uuid[], sqlc.arg(at)::timestamptz);

-- name: QueueEnd :exec
SELECT hagane_queue_end(sqlc.arg(batch_id)::uuid, sqlc.arg(at)::timestamptz);

-- name: QueueStaleRefs :many
SELECT batch_id::uuid AS batch_id, repo_id::uuid AS repo_id, coalesce(gitdb_id, 0)::bigint AS gitdb_id, refs::text[] AS refs
FROM hagane_queue_stale_refs();

-- name: QueueRefsGone :exec
SELECT hagane_queue_refs_gone(sqlc.arg(batch_id)::uuid);

-- name: QueuePosition :one
-- An active entry's place in its queue, from 1.
SELECT count(*)::bigint FROM merge_queue_entries o, merge_queue_entries e
WHERE e.id = sqlc.arg(id) AND o.repo_id = e.repo_id AND o.base_ref = e.base_ref AND o.state IN ('queued', 'batched') AND o.pos <= e.pos;
