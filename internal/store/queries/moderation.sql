-- name: CreateAbuseReport :one
SELECT * FROM hagane_abuse_report(sqlc.arg(kind)::text, sqlc.narg(repo_id)::uuid, sqlc.narg(issue_id)::uuid, sqlc.narg(comment_id)::uuid,
  sqlc.narg(package)::text, sqlc.narg(subject_id)::uuid, sqlc.arg(label)::text, sqlc.arg(excerpt)::text, sqlc.arg(category)::text,
  sqlc.arg(details)::text, sqlc.arg(at)::timestamptz);

-- name: EscalateAbuseReport :one
SELECT * FROM hagane_abuse_escalate(sqlc.arg(id)::uuid, sqlc.arg(at)::timestamptz);

-- name: DecideAbuseReport :one
SELECT (d.report).id::uuid AS id, d.frozen::text AS frozen
FROM hagane_abuse_decide(sqlc.arg(id)::uuid, sqlc.arg(as_admin)::boolean, sqlc.arg(state)::text, sqlc.arg(action)::text,
  sqlc.arg(note)::text, sqlc.arg(at)::timestamptz) AS d;

-- name: ListAbuseReports :many
-- Reports as RLS lets the caller read them, newest first: the
-- reporter's own (mine), a repo's maintainers' (repo_id), or the
-- enterprise's (route, if given).
SELECT a.*, coalesce(rp.login, '')::text AS reporter_login, coalesce(sp.login, '')::text AS subject_login,
  coalesce(dp.login, '')::text AS decided_by_login, coalesce(o.login || '/' || r.name, '')::text AS repo_name,
  coalesce(i.number, 0)::bigint AS issue_number
FROM abuse_reports a
LEFT JOIN principals rp ON rp.id = a.reporter_id
LEFT JOIN principals sp ON sp.id = a.subject_id
LEFT JOIN principals dp ON dp.id = a.decided_by
LEFT JOIN repos r ON r.id = a.repo_id
LEFT JOIN orgs o ON o.id = r.org_id
LEFT JOIN issues i ON i.id = a.issue_id
WHERE a.enterprise_id = hagane_current_enterprise()
  AND (NOT sqlc.arg(mine)::boolean OR a.reporter_id = hagane_current_principal())
  AND (sqlc.narg(repo_id)::uuid IS NULL OR (a.repo_id = sqlc.narg(repo_id)::uuid AND a.route = 'maintainers' AND hagane_abuse_maintains(a)))
  AND (sqlc.arg(route)::text = '' OR a.route = sqlc.arg(route)::text)
  AND (sqlc.arg(state)::text = 'all' OR a.state = sqlc.arg(state)::text)
  AND (sqlc.narg(only_id)::uuid IS NULL OR a.id = sqlc.narg(only_id)::uuid)
  AND (sqlc.narg(before)::timestamptz IS NULL OR (a.created_at, a.id) < (sqlc.narg(before)::timestamptz, sqlc.arg(before_id)::uuid))
ORDER BY a.created_at DESC, a.id DESC
LIMIT sqlc.arg(lim);

-- name: HideComment :one
SELECT hagane_comment_hide(sqlc.arg(comment_id)::uuid, sqlc.narg(reason)::text, sqlc.arg(at)::timestamptz)::boolean AS changed;

-- name: HiddenComments :many
SELECT h.comment_id, h.reason, h.hidden_at, coalesce(p.login, '')::text AS hidden_by_login
FROM hidden_comments h LEFT JOIN principals p ON p.id = h.hidden_by
WHERE h.comment_id = ANY(sqlc.arg(ids)::uuid[]);

-- name: OrgBlock :one
SELECT b.result::text AS result, b.principal_id::uuid AS principal_id
FROM hagane_org_block(sqlc.arg(org_id)::uuid, sqlc.arg(login)::text, sqlc.arg(blocking)::boolean, sqlc.arg(reason)::text,
  sqlc.arg(at)::timestamptz) AS b;

-- name: ListOrgBlocks :many
SELECT p.login, b.reason, coalesce(by_.login, '')::text AS blocked_by_login, b.created_at
FROM org_blocks b JOIN principals p ON p.id = b.principal_id LEFT JOIN principals by_ ON by_.id = b.blocked_by
WHERE b.org_id = sqlc.arg(org_id)
ORDER BY b.created_at DESC, p.login;

-- name: BlockedInOrg :one
SELECT hagane_blocked_in_org(sqlc.arg(org_id)::uuid)::boolean AS blocked;

