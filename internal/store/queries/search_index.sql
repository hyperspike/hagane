-- The distributed issue index's placement and feed (migration 00088,
-- internal/searchidx). A worker's, but for SearchScope.

-- name: SearchScope :many
SELECT s.repo_id::uuid AS repo_id, s.pulls::boolean AS pulls, s.confidential::boolean AS confidential,
  s.authored::boolean AS authored, s.assigned::boolean AS assigned FROM hagane_search_scope(sqlc.arg(repos)::text[], sqlc.arg(orgs)::text[]) s;

-- name: SearchInit :one
SELECT s.id::uuid AS id, s.shards::integer AS shards, s.replicas::integer AS replicas
FROM hagane_search_init(sqlc.arg(shards)::integer, sqlc.arg(replicas)::integer) s;

-- name: SearchHeartbeat :one
SELECT hagane_search_heartbeat(sqlc.arg(node)::text, sqlc.arg(instance)::uuid, sqlc.arg(addr)::text, sqlc.arg(starting)::boolean)::boolean AS ok;

-- name: SearchPlacement :many
SELECT s.shard::integer AS shard, s.slot::integer AS slot, s.node::text AS node, s.addr::text AS addr, s.epoch::bigint AS epoch,
       s.ready::boolean AS ready, s.live::boolean AS live
FROM hagane_search_placement(make_interval(secs => sqlc.arg(ttl_seconds)::float8)) s;

-- name: SearchLiveNodes :many
SELECT n::text AS id FROM hagane_search_live_nodes(make_interval(secs => sqlc.arg(ttl_seconds)::float8)) n;

-- name: SearchClaim :one
SELECT hagane_search_claim(sqlc.arg(shard)::integer, sqlc.arg(slot)::integer, sqlc.arg(epoch)::bigint, sqlc.arg(node)::text,
  sqlc.arg(instance)::uuid, make_interval(secs => sqlc.arg(ttl_seconds)::float8))::bigint AS epoch;

-- name: SearchSetReady :one
SELECT hagane_search_set_ready(sqlc.arg(shard)::integer, sqlc.arg(slot)::integer, sqlc.arg(epoch)::bigint, sqlc.arg(node)::text,
  sqlc.arg(ready)::boolean)::boolean AS ok;

-- name: SearchRelease :one
SELECT hagane_search_release(sqlc.arg(shard)::integer, sqlc.arg(slot)::integer, sqlc.arg(epoch)::bigint, sqlc.arg(node)::text,
  make_interval(secs => sqlc.arg(ttl_seconds)::float8))::boolean AS ok;

-- name: SearchHorizon :one
SELECT s.oldest::bigint AS oldest, s.next::bigint AS next, s.trimmed::bigint AS trimmed FROM hagane_search_horizon() s;

-- name: SearchChanges :many
SELECT s.xid::bigint AS xid, s.seq::bigint AS seq, s.issue_id::uuid AS issue_id
FROM hagane_search_changes(sqlc.arg(shard)::integer, sqlc.arg(after_xid)::bigint, sqlc.arg(after_seq)::bigint, sqlc.arg(until_xid)::bigint,
  sqlc.arg(lim)::integer) s;

-- name: SearchScan :many
SELECT s::uuid AS id FROM hagane_search_scan(sqlc.arg(shard)::integer, sqlc.arg(after_id)::uuid, sqlc.arg(lim)::integer) s;

-- name: SearchDocs :many
SELECT s.id::uuid AS id, s.repo_id::uuid AS repo_id, s.number::bigint AS number, s.kind::text AS kind, s.title::text AS title,
       s.body::text AS body, s.comment_text::text AS comment_text, s.state::text AS state,
       coalesce(s.author_id, '00000000-0000-0000-0000-000000000000')::uuid AS author_id,
       s.assignees::uuid[] AS assignees, s.labels::text[] AS labels, s.merged::boolean AS merged, s.draft::boolean AS draft,
       s.comments::integer AS comments, s.created_at::timestamptz AS created_at, s.updated_at::timestamptz AS updated_at,
       s.confidential::boolean AS confidential, coalesce(s.on_behalf_of, '00000000-0000-0000-0000-000000000000')::uuid AS on_behalf_of
FROM hagane_search_docs(sqlc.arg(shard)::integer, sqlc.arg(ids)::uuid[]) s;

-- name: SearchTrim :one
SELECT hagane_search_trim(sqlc.arg(before)::timestamptz)::integer AS trimmed;
