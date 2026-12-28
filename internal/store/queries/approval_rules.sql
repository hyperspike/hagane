-- name: RepoApprovalRules :many
SELECT * FROM approval_rules WHERE repo_id = sqlc.arg(repo_id) ORDER BY lower(name);

-- name: GetApprovalRule :one
SELECT * FROM approval_rules WHERE id = sqlc.arg(id) AND repo_id = sqlc.arg(repo_id);

-- name: CreateApprovalRule :one
INSERT INTO approval_rules (repo_id, name, required, branches, paths, created_by, created_at, updated_at)
VALUES (sqlc.arg(repo_id), sqlc.arg(name), sqlc.arg(required), sqlc.arg(branches)::text[], sqlc.arg(paths)::text[],
  hagane_current_principal(), sqlc.arg(at), sqlc.arg(at))
RETURNING *;

-- name: UpdateApprovalRule :one
UPDATE approval_rules SET name = sqlc.arg(name), required = sqlc.arg(required), branches = sqlc.arg(branches)::text[],
  paths = sqlc.arg(paths)::text[], updated_at = sqlc.arg(at)
WHERE id = sqlc.arg(id) AND repo_id = sqlc.arg(repo_id)
RETURNING *;

-- name: DeleteApprovalRule :execrows
DELETE FROM approval_rules WHERE id = sqlc.arg(id) AND repo_id = sqlc.arg(repo_id);

-- name: ApprovalRuleApprovers :many
SELECT * FROM approval_rule_approvers WHERE rule_id = ANY(sqlc.arg(ids)::uuid[]);

-- name: AddApprovalRuleUser :exec
INSERT INTO approval_rule_approvers (rule_id, principal_id) VALUES (sqlc.arg(rule_id), sqlc.arg(principal_id));

-- name: AddApprovalRuleTeam :exec
INSERT INTO approval_rule_approvers (rule_id, team_id) VALUES (sqlc.arg(rule_id), sqlc.arg(team_id));

-- name: ClearApprovalRuleApprovers :exec
DELETE FROM approval_rule_approvers WHERE rule_id = sqlc.arg(rule_id);
