-- name: RepoApprovalRules :many
SELECT * FROM approval_rules WHERE repo_id = sqlc.arg(repo_id)::uuid ORDER BY lower(name);

-- name: GetApprovalRule :one
SELECT * FROM approval_rules WHERE id = sqlc.arg(id) AND repo_id = sqlc.arg(repo_id)::uuid;

-- name: CreateApprovalRule :one
INSERT INTO approval_rules (repo_id, name, required, branches, paths, pusher_approvals, created_by, created_at, updated_at)
VALUES (sqlc.arg(repo_id)::uuid, sqlc.arg(name), sqlc.arg(required), sqlc.arg(branches)::text[], sqlc.arg(paths)::text[],
  sqlc.arg(pusher_approvals), hagane_current_principal(), sqlc.arg(at), sqlc.arg(at))
RETURNING *;

-- name: UpdateApprovalRule :one
UPDATE approval_rules SET name = sqlc.arg(name), required = sqlc.arg(required), branches = sqlc.arg(branches)::text[],
  paths = sqlc.arg(paths)::text[], pusher_approvals = sqlc.arg(pusher_approvals), updated_at = sqlc.arg(at)
WHERE id = sqlc.arg(id) AND repo_id = sqlc.arg(repo_id)::uuid
RETURNING *;

-- name: DeleteApprovalRule :execrows
DELETE FROM approval_rules WHERE id = sqlc.arg(id) AND repo_id = sqlc.arg(repo_id)::uuid;

-- name: ApprovalRuleApprovers :many
SELECT * FROM approval_rule_approvers WHERE rule_id = ANY(sqlc.arg(ids)::uuid[]);

-- name: AddApprovalRuleUser :exec
INSERT INTO approval_rule_approvers (rule_id, principal_id) VALUES (sqlc.arg(rule_id), sqlc.arg(principal_id));

-- name: AddApprovalRuleTeam :exec
INSERT INTO approval_rule_approvers (rule_id, team_id) VALUES (sqlc.arg(rule_id), sqlc.arg(team_id));

-- name: ClearApprovalRuleApprovers :exec
DELETE FROM approval_rule_approvers WHERE rule_id = sqlc.arg(rule_id);

-- Org rules (00372).

-- name: RepoOrgApprovalRules :many
-- The repo's org's rules whose property condition the repo meets; the
-- server matches their name patterns.
SELECT a.* FROM approval_rules a JOIN repos r ON r.org_id = a.org_id
WHERE r.id = sqlc.arg(repo_id)::uuid AND hagane_props_match(a.prop_include, a.prop_exclude, hagane_repo_property_values(r.id))
ORDER BY lower(a.name);

-- name: OrgApprovalRules :many
SELECT * FROM approval_rules WHERE org_id = sqlc.arg(org_id)::uuid ORDER BY lower(name);

-- name: GetOrgApprovalRule :one
SELECT * FROM approval_rules WHERE id = sqlc.arg(id) AND org_id = sqlc.arg(org_id)::uuid;

-- name: CreateOrgApprovalRule :one
INSERT INTO approval_rules (org_id, name, required, branches, paths, repo_include, repo_exclude, prop_include, prop_exclude,
  pusher_approvals, created_by, created_at, updated_at)
VALUES (sqlc.arg(org_id)::uuid, sqlc.arg(name), sqlc.arg(required), sqlc.arg(branches)::text[], sqlc.arg(paths)::text[],
  sqlc.arg(repo_include)::text[], sqlc.arg(repo_exclude)::text[], sqlc.arg(prop_include)::jsonb, sqlc.arg(prop_exclude)::jsonb,
  sqlc.arg(pusher_approvals), hagane_current_principal(), sqlc.arg(at), sqlc.arg(at))
RETURNING *;

-- name: UpdateOrgApprovalRule :one
UPDATE approval_rules SET name = sqlc.arg(name), required = sqlc.arg(required), branches = sqlc.arg(branches)::text[],
  paths = sqlc.arg(paths)::text[], repo_include = sqlc.arg(repo_include)::text[], repo_exclude = sqlc.arg(repo_exclude)::text[],
  prop_include = sqlc.arg(prop_include)::jsonb, prop_exclude = sqlc.arg(prop_exclude)::jsonb,
  pusher_approvals = sqlc.arg(pusher_approvals), updated_at = sqlc.arg(at)
WHERE id = sqlc.arg(id) AND org_id = sqlc.arg(org_id)::uuid
RETURNING *;

-- name: DeleteOrgApprovalRule :execrows
DELETE FROM approval_rules WHERE id = sqlc.arg(id) AND org_id = sqlc.arg(org_id)::uuid;

-- name: OrgApprover :one
-- A member of the org, by login; '' when there is none.
SELECT coalesce((SELECT p.id::text FROM org_members m JOIN principals p ON p.id = m.principal_id
  WHERE m.org_id = sqlc.arg(org_id)::uuid AND lower(p.login) = lower(sqlc.arg(login)) AND p.kind = 'user' AND p.deleted_at IS NULL), '')::text AS id;

-- name: OrgTeamID :one
-- A team of the org, by slug; '' when there is none.
SELECT coalesce((SELECT t.id::text FROM teams t WHERE t.org_id = sqlc.arg(org_id)::uuid AND t.slug = lower(sqlc.arg(slug)) AND t.deleted_at IS NULL), '')::text AS id;

-- name: OrgTeamRefs :many
SELECT t.id, t.slug, t.name FROM teams t WHERE t.org_id = sqlc.arg(org_id)::uuid AND t.id = ANY(sqlc.arg(ids)::uuid[]) AND t.deleted_at IS NULL;

-- Pushes and review requests (00372).

-- name: PullPushes :many
SELECT * FROM pull_pushes WHERE issue_id = sqlc.arg(issue_id) ORDER BY at, after_sha;

-- name: RecordPullPush :exec
SELECT hagane_record_pull_push(sqlc.arg(issue_id)::uuid, sqlc.arg(before)::text, sqlc.arg(after)::text, sqlc.arg(via)::text,
  sqlc.arg(at)::timestamptz);

-- name: PullOpenedPush :exec
SELECT hagane_pull_opened_push(sqlc.arg(issue_id)::uuid);

-- name: BranchPushed :exec
SELECT hagane_branch_pushed(sqlc.arg(repo_id)::uuid, sqlc.arg(ref)::text, sqlc.arg(after)::text, sqlc.narg(actor)::uuid,
  sqlc.arg(via)::text, sqlc.arg(at)::timestamptz);

-- name: PullPushed :exec
SELECT hagane_pull_pushed(sqlc.arg(issue_id)::uuid, sqlc.arg(before)::text, sqlc.arg(after)::text, sqlc.narg(actor)::uuid,
  sqlc.arg(via)::text, sqlc.arg(at)::timestamptz);

-- name: WorkerPullRules :many
SELECT x.id::uuid AS id, x.org_level::boolean AS org_level, x.branches::text[] AS branches, x.paths::text[] AS paths,
  x.repo_include::text[] AS repo_include, x.repo_exclude::text[] AS repo_exclude, x.repo_name::text AS repo_name,
  x.default_branch::text AS default_branch
FROM hagane_worker_pull_rules(sqlc.arg(issue_id)::uuid) AS x;

-- name: PullRuleRequests :many
SELECT rule_id FROM pull_rule_requests WHERE issue_id = sqlc.arg(issue_id);

-- name: RequestRuleReviews :many
SELECT x.rule_name::text AS rule_name, coalesce(x.login, '')::text AS login, coalesce(x.team, '')::text AS team
FROM hagane_request_rule_reviews(sqlc.arg(issue_id)::uuid, sqlc.arg(rule_ids)::uuid[], sqlc.narg(actor)::uuid,
  sqlc.arg(at)::timestamptz) AS x;

-- name: AskOwnerOnce :execrows
-- 1 when the pull request hasn't asked this CODEOWNERS entry before.
INSERT INTO pull_owner_requests (issue_id, owner, at) VALUES (sqlc.arg(issue_id), sqlc.arg(owner), sqlc.arg(at))
ON CONFLICT DO NOTHING;
