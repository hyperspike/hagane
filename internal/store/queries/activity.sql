-- The activity feed (docs/design/activity.md, migration 00082). A page
-- comes from hagane_activity; what each item is about (its issue, pull
-- request, comment, review, repo) is read live under RLS, so an item whose
-- subject is gone, or no longer readable, is dropped.

-- name: Activity :many
-- A page of a feed, newest first. One of org_ids, repo_id or actor_id is
-- set; in_org and in_repo narrow an actor's to one org or repo. A row with readable false is only a cursor (hagane_activity).
-- Absent ids are the nil uuid: a cursor row has none, and an event may
-- have no actor (Hagane's own) or no human behind it.
SELECT a.enterprise_id::uuid AS enterprise_id, a.seq::bigint AS seq, coalesce(a.id, '00000000-0000-0000-0000-000000000000'::uuid)::uuid AS id,
  coalesce(a.type, '')::text AS type, coalesce(a.org_id, '00000000-0000-0000-0000-000000000000'::uuid)::uuid AS org_id,
  coalesce(a.repo_id, '00000000-0000-0000-0000-000000000000'::uuid)::uuid AS repo_id, coalesce(a.actor_id, '00000000-0000-0000-0000-000000000000'::uuid)::uuid AS actor_id,
  coalesce(a.actor_login, '')::text AS actor_login, coalesce(a.actor_kind, '')::text AS actor_kind,
  coalesce(a.on_behalf_of, '00000000-0000-0000-0000-000000000000'::uuid)::uuid AS on_behalf_of, coalesce(a.on_behalf_login, '')::text AS on_behalf_login,
  coalesce(a.payload, 'null'::jsonb)::jsonb AS payload, a.at::timestamptz AS at, a.readable::boolean AS readable
FROM hagane_activity(sqlc.narg(org_ids)::uuid[], sqlc.narg(repo_id)::uuid, sqlc.narg(actor_id)::uuid, sqlc.narg(in_org)::uuid, sqlc.narg(in_repo)::uuid,
  sqlc.arg(types)::text[],
  sqlc.narg(before_at)::timestamptz, sqlc.narg(before_ent)::uuid, sqlc.narg(before_seq)::bigint, sqlc.arg(lim)::integer) a;

-- name: ActivityIssues :many
-- The issues and pull requests a page names, by repo and number, as they
-- are now. Each list is matched apart (sqlc has no unnest of two), so it
-- can return a few more than asked; the caller keeps the pairs it named.
SELECT i.repo_id, i.number, i.kind, i.title, i.state, coalesce(i.state_reason, '')::text AS state_reason,
  coalesce(p.draft, false)::boolean AS draft, (p.merged_at IS NOT NULL)::boolean AS merged,
  coalesce(p.base_ref, '')::text AS base_ref, coalesce(p.head_ref, '')::text AS head_ref
FROM issues i
LEFT JOIN pulls p ON p.issue_id = i.id
WHERE i.repo_id = ANY(sqlc.arg(repo_ids)::uuid[]) AND i.number = ANY(sqlc.arg(numbers)::bigint[]) AND i.deleted_at IS NULL;

-- name: ActivityComments :many
SELECT c.id, c.body FROM issue_comments c WHERE c.id = ANY(sqlc.arg(ids)::uuid[]) AND c.deleted_at IS NULL;

-- name: ActivityReviews :many
SELECT r.id, r.state, r.body FROM pull_reviews r WHERE r.id = ANY(sqlc.arg(ids)::uuid[]);

-- name: ActivityRepos :many
SELECT r.id, o.login AS owner, r.name, r.visibility FROM repos r JOIN orgs o ON o.id = r.org_id
WHERE r.id = ANY(sqlc.arg(ids)::uuid[]) AND r.deleted_at IS NULL;

-- name: ActivityForkSources :many
-- The names of the repos forks were made from, those the request can see.
SELECT r.id, o.login AS owner, r.name FROM repos r JOIN orgs o ON o.id = r.org_id
WHERE r.id = ANY(sqlc.arg(ids)::uuid[]) AND r.deleted_at IS NULL
  AND 'repo.metadata.read' = ANY(hagane_request_repo_perms(r.id));

-- name: ActivityTeams :many
SELECT t.id, t.slug, t.name FROM teams t WHERE t.id = ANY(sqlc.arg(ids)::uuid[]) AND t.deleted_at IS NULL;

-- name: ActivityOrgs :many
SELECT o.id, o.login FROM orgs o WHERE o.id = ANY(sqlc.arg(ids)::uuid[]) AND o.personal_principal_id IS NULL;

-- name: MyActivityOrgs :many
-- The orgs a dashboard reads (listMyActivity): those the caller belongs to
-- in its enterprise (an agent: its human's), by login, at most 199. The
-- caller's own repos' personal org is added by the server.
SELECT o.id FROM orgs o
WHERE o.enterprise_id = hagane_current_enterprise()
  AND o.deleted_at IS NULL
  AND o.personal_principal_id IS NULL
  AND hagane_is_org_member(hagane_current_principal(), o.id)
ORDER BY o.login COLLATE "C"
LIMIT 199;
