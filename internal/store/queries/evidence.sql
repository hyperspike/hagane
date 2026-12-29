-- Evidence (00710): artifacts on issues and pull requests, and their versions.

-- name: LockEvidence :exec
-- Takes turns on an issue's evidence until the transaction ends, so two
-- writers can't take one number or one name.
SELECT pg_advisory_xact_lock(hashtextextended('evidence:' || sqlc.arg(issue_id)::uuid::text, 0));

-- name: EvidenceCounts :one
-- An issue's live evidence, and the highest number it has used.
SELECT count(*) FILTER (WHERE deleted_at IS NULL)::int AS live, coalesce(max(number), 0)::int AS top
FROM evidence WHERE issue_id = sqlc.arg(issue_id)::uuid;

-- name: CreateEvidence :one
INSERT INTO evidence (repo_id, issue_id, number, name, type, description, creator_id, on_behalf_of, created_at, updated_at)
VALUES (sqlc.arg(repo_id), sqlc.arg(issue_id), sqlc.arg(number), sqlc.arg(name), sqlc.arg(type), sqlc.arg(description),
  sqlc.arg(creator_id), sqlc.narg(on_behalf_of), sqlc.arg(at)::timestamptz, sqlc.arg(at)::timestamptz)
RETURNING *;

-- name: ListEvidence :many
-- An issue's live evidence by number, each with its latest version. An empty
-- commit is any; else the latest version names it, or (uncommitted) none.
SELECT sqlc.embed(e), v.id AS version_id, v.commit_sha, v.url, v.writer_id, v.on_behalf_of AS version_on_behalf_of,
  v.created_at AS version_at, coalesce(b.content, '')::text AS body
FROM evidence e JOIN evidence_versions v ON v.artifact_id = e.id AND v.version = e.latest_version
LEFT JOIN evidence_bodies b ON b.id = v.body_id
WHERE e.issue_id = sqlc.arg(issue_id)::uuid AND e.deleted_at IS NULL
  AND (sqlc.arg(type)::text = '' OR e.type = sqlc.arg(type)::text)
  AND (sqlc.arg(commit)::text = '' OR v.commit_sha = sqlc.arg(commit)::text OR (sqlc.arg(uncommitted)::boolean AND v.commit_sha IS NULL))
ORDER BY e.number
LIMIT sqlc.arg(lim)::int OFFSET sqlc.arg(off)::int;

-- name: GetEvidence :one
-- A live piece of evidence by number, or (number 0) by name.
SELECT sqlc.embed(e), v.id AS version_id, v.commit_sha, v.url, v.writer_id, v.on_behalf_of AS version_on_behalf_of,
  v.created_at AS version_at, coalesce(b.content, '')::text AS body
FROM evidence e JOIN evidence_versions v ON v.artifact_id = e.id AND v.version = e.latest_version
LEFT JOIN evidence_bodies b ON b.id = v.body_id
WHERE e.issue_id = sqlc.arg(issue_id)::uuid AND e.deleted_at IS NULL
  AND CASE WHEN sqlc.arg(number)::int > 0 THEN e.number = sqlc.arg(number)::int ELSE lower(e.name) = lower(sqlc.arg(name)::text) END;

-- name: EvidenceVersions :many
-- A piece of evidence's versions, newest first, without their bodies.
SELECT v.id, v.version, v.url, v.commit_sha, v.restored_from, v.writer_id, v.on_behalf_of, v.run_number, v.job_name,
  v.agent_task_number, v.by_agent, (v.signature IS NOT NULL)::boolean AS signed, v.sign_error, v.created_at,
  v.signature, v.sign_tries, coalesce(v.signed_at, 'epoch')::timestamptz AS signed_at, (v.sign_next_at IS NOT NULL AND v.signature IS NULL)::boolean AS sign_pending,
  coalesce(b.size, 0)::bigint AS size, coalesce(b.sha256, '')::text AS sha256
FROM evidence_versions v LEFT JOIN evidence_bodies b ON b.id = v.body_id
WHERE v.artifact_id = sqlc.arg(artifact_id)::uuid
ORDER BY v.version DESC
LIMIT sqlc.arg(lim)::int OFFSET sqlc.arg(off)::int;

-- name: EvidenceVersionCount :one
SELECT count(*)::int FROM evidence_versions WHERE artifact_id = sqlc.arg(artifact_id)::uuid;

-- name: GetEvidenceVersion :one
-- One version, with its body.
SELECT v.id, v.version, v.url, v.commit_sha, v.restored_from, v.writer_id, v.on_behalf_of, v.run_number, v.job_name,
  v.agent_task_number, v.by_agent, (v.signature IS NOT NULL)::boolean AS signed, v.sign_error, v.created_at,
  v.signature, v.sign_tries, coalesce(v.signed_at, 'epoch')::timestamptz AS signed_at, (v.sign_next_at IS NOT NULL AND v.signature IS NULL)::boolean AS sign_pending,
  coalesce(b.size, 0)::bigint AS size, coalesce(b.sha256, '')::text AS sha256, coalesce(b.content, '')::text AS body
FROM evidence_versions v LEFT JOIN evidence_bodies b ON b.id = v.body_id
WHERE v.artifact_id = sqlc.arg(artifact_id)::uuid AND v.version = sqlc.arg(version)::int;

-- name: PutEvidenceBody :one
-- The body's row for the artifact: the one it has with these bytes, or a
-- new one.
WITH ins AS (
  INSERT INTO evidence_bodies (artifact_id, repo_id, issue_id, sha256, size, content)
  VALUES (sqlc.arg(artifact_id), sqlc.arg(repo_id), sqlc.arg(issue_id), sqlc.arg(sha256), sqlc.arg(size), sqlc.arg(content))
  ON CONFLICT (artifact_id, sha256) DO NOTHING
  RETURNING id)
SELECT id FROM ins
UNION ALL
SELECT b.id FROM evidence_bodies b WHERE b.artifact_id = sqlc.arg(artifact_id) AND b.sha256 = sqlc.arg(sha256)
LIMIT 1;

-- name: InsertEvidenceVersion :one
-- Who wrote it, and from what, comes from the credential (00710's trigger).
-- sign asks for it to be signed (A3); a job's, an agent task's and an
-- agent's are signed whether asked or not (00712's trigger).
INSERT INTO evidence_versions (artifact_id, repo_id, issue_id, version, body_id, url, commit_sha, restored_from, on_behalf_of, created_at,
  sign_next_at)
VALUES (sqlc.arg(artifact_id), sqlc.arg(repo_id), sqlc.arg(issue_id), sqlc.arg(version), sqlc.narg(body_id), sqlc.narg(url),
  sqlc.narg(commit_sha), sqlc.narg(restored_from), sqlc.narg(on_behalf_of), sqlc.arg(at)::timestamptz,
  CASE WHEN sqlc.arg(sign)::boolean THEN sqlc.arg(at)::timestamptz END)
RETURNING id, run_number, job_name, agent_task_number, by_agent, (sign_next_at IS NOT NULL)::boolean AS to_sign;

-- name: SetEvidenceLatest :exec
UPDATE evidence SET latest_version = sqlc.arg(version), updated_at = sqlc.arg(at)::timestamptz
WHERE id = sqlc.arg(id) AND deleted_at IS NULL;

-- name: SetEvidenceDescription :exec
UPDATE evidence SET description = sqlc.arg(description), updated_at = sqlc.arg(at)::timestamptz
WHERE id = sqlc.arg(id) AND deleted_at IS NULL;

-- name: DeleteEvidence :exec
UPDATE evidence SET deleted_at = sqlc.arg(at)::timestamptz, deleted_by = sqlc.arg(by)
WHERE id = sqlc.arg(id) AND deleted_at IS NULL;

-- name: EvidenceHidden :one
-- Of versions, those an agent may not read here (00710).
SELECT hagane_agent_evidence_hidden(sqlc.arg(repo)::uuid, sqlc.arg(ids)::uuid[])::uuid[] AS ids;

-- name: SetEvidenceAttachments :exec
SELECT hagane_set_evidence_attachments(sqlc.arg(version_id)::uuid, sqlc.arg(named)::uuid[], sqlc.arg(seen)::uuid[]);

-- name: PruneEvidence :one
-- For the leader's daily job (no principal).
SELECT hagane_evidence_prune(sqlc.arg(at)::timestamptz, sqlc.arg(lim)::int)::bigint AS n;

-- name: OrgEvidenceRetention :one
SELECT org_days, enterprise_days, audit_days, window_days::int AS window_days FROM hagane_org_evidence_retention(sqlc.arg(org)::uuid);

-- name: SetOrgEvidenceRetention :one
SELECT coalesce(hagane_set_org_evidence_retention(sqlc.arg(org)::uuid, sqlc.narg(days)::int), 0)::int AS was;

-- name: EnterpriseEvidenceRetention :one
SELECT days, audit_days FROM hagane_enterprise_evidence_retention(sqlc.arg(enterprise_id)::uuid);

-- name: SetEnterpriseEvidenceRetention :one
SELECT ok::boolean AS ok, was FROM hagane_set_enterprise_evidence_retention(sqlc.arg(enterprise_id)::uuid, sqlc.narg(days)::int);

-- name: EvidenceSignClaim :many
-- Versions due to be signed (or the one id), for five minutes (00712).
SELECT x.id::uuid AS id, x.repo_id::uuid AS repo_id, x.tries::int AS tries, x.digest::text AS digest, x.facts::jsonb AS facts
FROM hagane_evidence_sign_claim(sqlc.narg(id)::uuid, sqlc.arg(lim)::int, sqlc.arg(now)::timestamptz) x;

-- name: EvidenceSigned :exec
SELECT hagane_evidence_signed(sqlc.arg(id)::uuid, sqlc.arg(bundle)::bytea, sqlc.arg(key_id)::text, sqlc.arg(now)::timestamptz);

-- name: EvidenceSignFailed :exec
SELECT hagane_evidence_sign_failed(sqlc.arg(id)::uuid, sqlc.arg(error)::text, sqlc.arg(now)::timestamptz);

-- name: EvidenceFromBase :one
-- Whether a version was written from its repository, as required_evidence
-- needs (00713).
SELECT hagane_evidence_from_base(sqlc.arg(id)::uuid)::boolean AS ok;
