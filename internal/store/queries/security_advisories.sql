-- Private vulnerability reports and repository security advisories
-- (docs/design/security-advisories.md, 00340). Row policies decide who
-- sees and writes each.

-- name: PrivateVulnerabilityReporting :one
SELECT private_vulnerability_reporting FROM repos WHERE id = sqlc.arg(id);

-- name: SetPrivateVulnerabilityReporting :exec
UPDATE repos SET private_vulnerability_reporting = sqlc.arg(enabled) WHERE id = sqlc.arg(id);

-- name: AdvisoryManager :one
SELECT hagane_advisory_manager(sqlc.arg(repo_id)::uuid)::boolean AS manager;

-- name: AdvisoryInsider :one
SELECT hagane_request_advisory_insider(sqlc.arg(repo_id)::uuid, sqlc.arg(id)::uuid, sqlc.narg(author)::uuid)::boolean AS insider;

-- name: InsertSecurityAdvisory :one
INSERT INTO security_advisories (enterprise_id, repo_id, ghsa_id, state, reported, summary, description, severity, cvss_vector, cvss_score,
  cwe_ids, vulnerabilities, author_id, created_at, updated_at)
VALUES (sqlc.arg(enterprise_id), sqlc.arg(repo_id), sqlc.arg(ghsa_id), sqlc.arg(state), sqlc.arg(reported), sqlc.arg(summary), sqlc.arg(description),
  sqlc.narg(severity), sqlc.narg(cvss_vector), sqlc.narg(cvss_score), sqlc.arg(cwe_ids)::text[], sqlc.arg(vulnerabilities)::jsonb,
  sqlc.arg(author_id), sqlc.arg(at), sqlc.arg(at))
RETURNING *;

-- name: SecurityAdvisory :one
SELECT * FROM security_advisories WHERE repo_id = sqlc.arg(repo_id) AND ghsa_id = sqlc.arg(ghsa_id);

-- name: ListSecurityAdvisories :many
-- Newest first, of the states asked for, after the cursor.
SELECT * FROM security_advisories
WHERE repo_id = sqlc.arg(repo_id) AND state = ANY(sqlc.arg(states)::text[])
  AND (sqlc.narg(before_at)::timestamptz IS NULL OR (created_at, id) < (sqlc.narg(before_at), sqlc.narg(before_id)::uuid))
ORDER BY created_at DESC, id DESC LIMIT sqlc.arg(lim);

-- name: UpdateSecurityAdvisory :one
UPDATE security_advisories SET state = sqlc.arg(state), summary = sqlc.arg(summary), description = sqlc.arg(description),
  severity = sqlc.narg(severity), cvss_vector = sqlc.narg(cvss_vector), cvss_score = sqlc.narg(cvss_score),
  cwe_ids = sqlc.arg(cwe_ids)::text[], vulnerabilities = sqlc.arg(vulnerabilities)::jsonb, updated_at = sqlc.arg(at)
WHERE id = sqlc.arg(id)
RETURNING *;

-- name: SecurityAdvisoryCollaborators :many
SELECT principal_id, added_by, at FROM security_advisory_collaborators WHERE advisory_id = sqlc.arg(advisory_id) ORDER BY at, principal_id;

-- name: AddSecurityAdvisoryCollaborator :execrows
INSERT INTO security_advisory_collaborators (advisory_id, principal_id, added_by, at)
VALUES (sqlc.arg(advisory_id), sqlc.arg(principal_id), hagane_current_principal(), sqlc.arg(at))
ON CONFLICT DO NOTHING;

-- name: RemoveSecurityAdvisoryCollaborator :execrows
DELETE FROM security_advisory_collaborators WHERE advisory_id = sqlc.arg(advisory_id) AND principal_id = sqlc.arg(principal_id);

-- name: SecurityAdvisoryComments :many
SELECT * FROM security_advisory_comments WHERE advisory_id = sqlc.arg(advisory_id) ORDER BY created_at, id LIMIT 1000;

-- name: InsertSecurityAdvisoryComment :one
INSERT INTO security_advisory_comments (advisory_id, author_id, body, created_at)
VALUES (sqlc.arg(advisory_id), hagane_current_principal(), sqlc.arg(body), sqlc.arg(at))
RETURNING *;

-- name: AdvisoryNotify :one
SELECT hagane_advisory_notify(sqlc.arg(id)::uuid, sqlc.arg(event)::text, sqlc.arg(at)::timestamptz)::int AS notified;
