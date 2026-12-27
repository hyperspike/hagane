-- name: OrgSlack :many
SELECT org_id, team_id, team_name, installed_by, installed_at FROM slack_workspaces WHERE org_id = sqlc.arg(org_id);

-- name: BeginSlackInstall :exec
INSERT INTO slack_flows (state_hash, kind, org_id, principal_id, expires_at)
VALUES (sqlc.arg(state_hash), 'install', sqlc.arg(org_id), hagane_current_principal(), sqlc.arg(expires_at));

-- name: TakeSlackInstall :many
DELETE FROM slack_flows WHERE state_hash = sqlc.arg(state_hash) AND kind = 'install' AND org_id = sqlc.arg(org_id)
  AND expires_at > sqlc.arg(now)
RETURNING org_id;

-- name: SaveSlackWorkspace :exec
INSERT INTO slack_workspaces (org_id, team_id, team_name, bot_user_id, bot_token, installed_by, installed_at)
VALUES (sqlc.arg(org_id), sqlc.arg(team_id), sqlc.arg(team_name), sqlc.arg(bot_user_id), sqlc.arg(bot_token), hagane_current_principal(), sqlc.arg(at))
ON CONFLICT (org_id) DO UPDATE SET team_id = EXCLUDED.team_id, team_name = EXCLUDED.team_name, bot_user_id = EXCLUDED.bot_user_id,
  bot_token = EXCLUDED.bot_token, installed_by = EXCLUDED.installed_by, installed_at = EXCLUDED.installed_at;

-- name: DeleteSlackWorkspace :execrows
DELETE FROM slack_workspaces WHERE org_id = sqlc.arg(org_id);

-- name: SlackWorkspace :many
SELECT w.org_id::uuid AS org_id, w.enterprise_id::uuid AS enterprise_id, w.org_login::text AS org_login, w.bot_token::text AS bot_token
FROM hagane_slack_workspace(sqlc.arg(team)::text) w;

-- name: SlackUser :one
SELECT coalesce(hagane_slack_user(sqlc.arg(team)::text, sqlc.arg(slack_user)::text), '00000000-0000-0000-0000-000000000000'::uuid)::uuid AS principal_id;

-- name: SlackLinkBegin :exec
SELECT hagane_slack_link_begin(sqlc.arg(team)::text, sqlc.arg(slack_user)::text, sqlc.arg(hash)::bytea, sqlc.arg(until)::timestamptz);

-- name: SlackLinkFinish :one
SELECT (t IS NOT NULL)::boolean AS linked, coalesce(t, '')::text AS team_name FROM hagane_slack_link_finish(sqlc.arg(hash)::bytea, sqlc.arg(at)::timestamptz) t;

-- name: SlackUnlink :one
SELECT hagane_slack_unlink(sqlc.arg(team)::text, sqlc.arg(slack_user)::text)::boolean AS unlinked;
