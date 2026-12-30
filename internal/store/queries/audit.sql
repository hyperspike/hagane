-- The audit log, under RLS (the tenant's records), newest first.

-- name: ListAuditLog :many
-- org_id narrows to one org's records; org_login does the same by login.
-- event matches exactly, or as a prefix when it ends in a dot.
SELECT a.seq, a.at, a.event, a.operation, a.actor_id, a.actor_login, a.actor_kind, a.on_behalf_login, a.credential_id,
  a.resource, a.approval_id, a.approved_by_login, a.source_ip, a.user_agent, a.detail, a.hash, a.prev_hash, a.run,
  coalesce(o.login, '')::text AS org_login, a.pii_version, a.pii_shredded, a.pii_salts, a.pii_commits
FROM audit_log a LEFT JOIN orgs o ON o.id = a.org_id
WHERE a.enterprise_id = sqlc.arg(enterprise_id)
  AND (sqlc.narg(org_id)::uuid IS NULL OR a.org_id = sqlc.narg(org_id)::uuid)
  AND (sqlc.arg(org_login)::text = '' OR lower(o.login) = lower(sqlc.arg(org_login)::text))
  AND (sqlc.arg(actor)::text = '' OR lower(a.actor_login) = lower(sqlc.arg(actor)::text)
    OR a.pii_subjects[1] IN (SELECT p.id FROM principals p WHERE p.enterprise_id = sqlc.arg(enterprise_id)
                             AND lower(p.login) = lower(sqlc.arg(actor)::text)))
  AND (sqlc.arg(event)::text = '' OR a.event = sqlc.arg(event)::text
    OR (right(sqlc.arg(event)::text, 1) = '.' AND starts_with(a.event, sqlc.arg(event)::text)))
  AND (sqlc.arg(resource)::text = '' OR a.resource = sqlc.arg(resource)::text)
  AND (sqlc.arg(run)::text = '' OR a.run = sqlc.arg(run)::text)
  AND (sqlc.narg(since)::timestamptz IS NULL OR a.at >= sqlc.narg(since)::timestamptz)
  AND (sqlc.narg(until)::timestamptz IS NULL OR a.at < sqlc.narg(until)::timestamptz)
  AND (sqlc.arg(before_seq)::bigint = 0 OR a.seq < sqlc.arg(before_seq)::bigint)
ORDER BY a.seq DESC
LIMIT sqlc.arg(lim);

-- name: VerifyAuditLog :one
SELECT checked::bigint AS checked, anchors_checked::bigint AS anchors_checked, coalesce(broken_at, 0)::bigint AS broken_at,
  coalesce(last_seq, 0)::bigint AS last_seq, coalesce(last_hash, ''::bytea)::bytea AS last_hash,
  coalesce(first_seq, 0)::bigint AS first_seq
FROM hagane_audit_verify(sqlc.arg(enterprise_id)::uuid, sqlc.arg(from_seq)::bigint);

-- name: ExportAuditLog :many
-- As ListAuditLog, oldest first from from_seq.
SELECT a.seq, a.at, a.event, a.operation, a.actor_id, a.actor_login, a.actor_kind, a.on_behalf_login, a.credential_id,
  a.resource, a.approval_id, a.approved_by_login, a.source_ip, a.user_agent, a.detail, a.hash, a.prev_hash, a.run,
  coalesce(o.login, '')::text AS org_login, a.pii_version, a.pii_shredded, a.pii_salts, a.pii_commits
FROM audit_log a LEFT JOIN orgs o ON o.id = a.org_id
WHERE a.enterprise_id = sqlc.arg(enterprise_id)
  AND (sqlc.narg(org_id)::uuid IS NULL OR a.org_id = sqlc.narg(org_id)::uuid)
  AND (sqlc.arg(org_login)::text = '' OR lower(o.login) = lower(sqlc.arg(org_login)::text))
  AND (sqlc.arg(actor)::text = '' OR lower(a.actor_login) = lower(sqlc.arg(actor)::text)
    OR a.pii_subjects[1] IN (SELECT p.id FROM principals p WHERE p.enterprise_id = sqlc.arg(enterprise_id)
                             AND lower(p.login) = lower(sqlc.arg(actor)::text)))
  AND (sqlc.arg(event)::text = '' OR a.event = sqlc.arg(event)::text
    OR (right(sqlc.arg(event)::text, 1) = '.' AND starts_with(a.event, sqlc.arg(event)::text)))
  AND (sqlc.arg(resource)::text = '' OR a.resource = sqlc.arg(resource)::text)
  AND (sqlc.arg(run)::text = '' OR a.run = sqlc.arg(run)::text)
  AND (sqlc.narg(since)::timestamptz IS NULL OR a.at >= sqlc.narg(since)::timestamptz)
  AND (sqlc.narg(until)::timestamptz IS NULL OR a.at < sqlc.narg(until)::timestamptz)
  AND a.seq >= sqlc.arg(from_seq)::bigint
ORDER BY a.seq
LIMIT sqlc.arg(lim);

-- name: ListAuditAnchors :many
SELECT seq, hash, at, location, retain_until FROM audit_anchors
WHERE enterprise_id = sqlc.arg(enterprise_id) AND (sqlc.arg(before_seq)::bigint = 0 OR seq < sqlc.arg(before_seq)::bigint)
ORDER BY seq DESC
LIMIT sqlc.arg(lim);

-- name: AuditStatus :one
SELECT coalesce(retention_days, 0)::int AS retention_days, head_seq::bigint AS head_seq, anchored_seq::bigint AS anchored_seq,
  coalesce(anchored_at, 'epoch')::timestamptz AS anchored_at, pruned_through::bigint AS pruned_through,
  (retention_days IS NOT NULL)::boolean AS has_retention, (anchored_at IS NOT NULL)::boolean AS anchored
FROM hagane_audit_status(sqlc.arg(enterprise_id)::uuid);

-- name: SetAuditRetention :one
SELECT hagane_set_audit_retention(sqlc.arg(enterprise_id)::uuid, sqlc.narg(days)::int)::boolean AS ok;

-- ---- streams ----

-- name: ListAuditStreams :many
SELECT id, name, kind, url, enabled, delivered_seq, last_error, last_attempt_at, last_success_at, created_at, classes,
  signals_at
FROM audit_streams WHERE enterprise_id = sqlc.arg(enterprise_id) AND deleted_at IS NULL
  AND (sqlc.narg(id)::uuid IS NULL OR id = sqlc.narg(id)::uuid)
ORDER BY lower(name), id;

-- name: CreateAuditStream :one
-- A new stream starts at the chain's head, or with backfill at its start.
-- Signals start from now either way: they aren't kept long enough to be
-- worth sending again.
INSERT INTO audit_streams (id, enterprise_id, name, kind, url, secret, enabled, delivered_seq, created_by, created_at, updated_at,
  classes, signals_at)
VALUES (sqlc.arg(id), sqlc.arg(enterprise_id), sqlc.arg(name), sqlc.arg(kind), sqlc.arg(url), sqlc.arg(secret), sqlc.arg(enabled),
  CASE WHEN sqlc.arg(backfill)::boolean THEN 0
    ELSE coalesce((SELECT max(seq) FROM audit_log WHERE enterprise_id = sqlc.arg(enterprise_id)), 0) END,
  hagane_current_principal(), sqlc.arg(at), sqlc.arg(at), sqlc.arg(classes)::text[], sqlc.arg(at))
RETURNING id;

-- name: UpdateAuditStream :execrows
UPDATE audit_streams SET name = coalesce(sqlc.narg(name), name), url = coalesce(sqlc.narg(url), url),
  secret = coalesce(sqlc.narg(secret), secret), enabled = coalesce(sqlc.narg(enabled), enabled),
  classes = coalesce(sqlc.narg(classes)::text[], classes), signals_at = coalesce(signals_at, sqlc.arg(at)),
  last_error = CASE WHEN sqlc.narg(url)::text IS NOT NULL OR sqlc.narg(secret)::text IS NOT NULL THEN '' ELSE last_error END,
  updated_at = sqlc.arg(at)
WHERE id = sqlc.arg(id) AND enterprise_id = sqlc.arg(enterprise_id) AND deleted_at IS NULL;

-- name: DeleteAuditStream :execrows
UPDATE audit_streams SET deleted_at = sqlc.arg(at)::timestamptz, enabled = false, updated_at = sqlc.arg(at)::timestamptz
WHERE id = sqlc.arg(id) AND enterprise_id = sqlc.arg(enterprise_id) AND deleted_at IS NULL;

-- ---- the worker's (no principal) ----

-- name: AuditUnanchored :many
SELECT enterprise_id::uuid AS enterprise_id, slug::text AS slug, seq::bigint AS seq, hash::bytea AS hash
FROM hagane_audit_unanchored();

-- name: RecordAuditAnchor :one
SELECT hagane_audit_record_anchor(sqlc.arg(enterprise_id)::uuid, sqlc.arg(seq)::bigint, sqlc.arg(hash)::bytea,
  sqlc.arg(at)::timestamptz, sqlc.arg(location)::text, sqlc.arg(retain_until)::timestamptz)::boolean AS ok;

-- name: PendingAuditStreams :many
SELECT id::uuid AS id, enterprise_id::uuid AS enterprise_id, slug::text AS slug, kind::text AS kind, url::text AS url,
  secret::text AS secret, delivered_seq::bigint AS delivered_seq, classes::text[] AS classes,
  signals_at::timestamptz AS signals_at, signals_id::bigint AS signals_id,
  coalesce(retry_after, 'epoch')::timestamptz AS retry_after, findings_at::timestamptz AS findings_at,
  findings_id::uuid AS findings_id
FROM hagane_audit_pending_streams();

-- name: AuditStreamFindings :many
SELECT id::uuid AS id, raised_at::timestamptz AS raised_at, rule_id::text AS rule_id, severity::text AS severity,
  mode::text AS mode, state::text AS state, response::text AS response, group_key::text AS group_key,
  coalesce(principal_id, '00000000-0000-0000-0000-000000000000')::uuid AS principal_id, principal_login::text AS principal_login, principal_kind::text AS principal_kind,
  on_behalf_login::text AS on_behalf_login, coalesce(credential_id, '00000000-0000-0000-0000-000000000000')::uuid AS credential_id, org_login::text AS org_login, run::text AS run,
  source_ip::text AS source_ip, first_at::timestamptz AS first_at, last_at::timestamptz AS last_at, count::bigint AS count,
  evidence::jsonb AS evidence
FROM hagane_audit_stream_findings(sqlc.arg(id)::uuid, sqlc.arg(until)::timestamptz, sqlc.arg(lim)::int);

-- name: AuditStreamFindingsResult :exec
SELECT hagane_audit_stream_findings_result(sqlc.arg(id)::uuid, sqlc.arg(through_at)::timestamptz, sqlc.arg(through_id)::uuid,
  sqlc.arg(err)::text, sqlc.arg(at)::timestamptz);

-- name: AuditStreamSignalsResult :exec
SELECT hagane_audit_stream_signals_result(sqlc.arg(id)::uuid, sqlc.arg(through_at)::timestamptz, sqlc.arg(through_id)::bigint,
  sqlc.arg(err)::text, sqlc.arg(at)::timestamptz);

-- name: StreamSignalNames :many
SELECT kind::text AS kind, id::uuid AS id, name::text AS name
FROM hagane_signal_names(sqlc.arg(principals)::uuid[], sqlc.arg(orgs)::uuid[], sqlc.arg(repos)::uuid[]);

-- name: AuditStreamBatch :many
SELECT a.seq, a.at, a.event, a.operation, a.actor_id, a.actor_login, a.actor_kind, a.on_behalf_login, a.credential_id,
  a.resource, a.approval_id, a.approved_by_login, a.source_ip, a.user_agent, a.detail, a.hash, a.prev_hash, a.run,
  coalesce((SELECT login FROM orgs WHERE id = a.org_id), '')::text AS org_login, a.pii_version, a.pii_shredded, a.pii_salts, a.pii_commits
FROM hagane_audit_stream_batch(sqlc.arg(id)::uuid, sqlc.arg(lim)::int) a;

-- name: AuditStreamResult :exec
SELECT hagane_audit_stream_result(sqlc.arg(id)::uuid, sqlc.arg(through)::bigint, sqlc.arg(err)::text, sqlc.arg(at)::timestamptz);

-- name: PruneAuditLog :many
SELECT enterprise_id::uuid AS enterprise_id, through::bigint AS through, removed::bigint AS removed
FROM hagane_audit_prune(sqlc.arg(at)::timestamptz);

-- ---- personal data (00520) ----

-- name: AuditPII :many
-- The envelopes of records' people, with their keys (NULL once shredded).
SELECT seq::bigint AS seq, role::smallint AS role, subject_id::uuid AS subject_id, key_id::uuid AS key_id,
  sealed::bytea AS sealed, coalesce(wrapped, '')::text AS wrapped
FROM hagane_audit_pii(sqlc.arg(enterprise_id)::uuid, sqlc.arg(seqs)::bigint[]);

-- name: AuditUnsealed :many
SELECT enterprise_id::uuid AS enterprise_id, seq::bigint AS seq, subjects::uuid[] AS subjects, salts::bytea[] AS salts,
  actor_login::text AS actor_login, source_ip::text AS source_ip, user_agent::text AS user_agent,
  on_behalf_login::text AS on_behalf_login, approved_by_login::text AS approved_by_login
FROM hagane_audit_unsealed(sqlc.arg(lim)::int);

-- name: AuditLiveKeys :many
SELECT id::uuid AS id, subject_id::uuid AS subject_id, wrapped::text AS wrapped
FROM hagane_audit_live_keys(sqlc.arg(enterprise_id)::uuid, sqlc.arg(subjects)::uuid[]);

-- name: AuditPutKey :one
SELECT id::uuid AS id, wrapped::text AS wrapped
FROM hagane_audit_put_key(sqlc.arg(enterprise_id)::uuid, sqlc.arg(subject)::uuid, sqlc.arg(id)::uuid, sqlc.arg(wrapped)::text,
  sqlc.arg(at)::timestamptz);

-- name: AuditSeal :one
SELECT hagane_audit_seal(sqlc.arg(enterprise_id)::uuid, sqlc.arg(seq)::bigint, sqlc.arg(envs)::jsonb)::int AS sealed;

-- name: ShredAuditSubject :one
SELECT status::text AS status, coalesce(shred_id, '00000000-0000-0000-0000-000000000000')::uuid AS shred_id,
  keys::bigint AS keys, envelopes::bigint AS envelopes, unsealed::bigint AS unsealed, redacted::bigint AS redacted,
  seq::bigint AS seq
FROM hagane_audit_shred(sqlc.arg(enterprise_id)::uuid, sqlc.arg(subject)::uuid, sqlc.arg(reason)::text,
  sqlc.arg(reference)::text, sqlc.arg(operator)::text, sqlc.arg(source_ip)::text, sqlc.arg(user_agent)::text,
  sqlc.arg(at)::timestamptz);

-- name: ListAuditShreds :many
SELECT s.id, s.subject_id, s.reason, s.reference, coalesce(p.login, '')::text AS requested_by, s.operator, s.at, s.keys,
  s.envelopes, s.unsealed, s.redacted, s.seq
FROM audit_shreds s LEFT JOIN principals p ON p.id = s.requested_by
WHERE s.enterprise_id = sqlc.arg(enterprise_id)
ORDER BY s.at DESC, s.id
LIMIT sqlc.arg(lim);

-- ---- the Iceberg export (00521) ----

-- name: GetAuditLake :many
SELECT l.enabled, l.warehouse, l.region, l.endpoint, l.path_style, l.auth, l.access_key_id, l.role_arn, l.audience,
  l.sts_endpoint, l.interval_minutes, l.generation, l.metadata_location, l.through_seq, l.last_error, l.last_attempt_at,
  l.last_success_at, e.slug, l.mode, l.tables, l.kms_key, l.tenant_id, l.client_id, l.service_account, l.catalog,
  l.catalog_uri, l.catalog_warehouse, l.catalog_namespace, l.catalog_id, l.catalog_auth, l.catalog_scope,
  l.catalog_synced, l.catalog_error
FROM audit_lakes l JOIN enterprises e ON e.id = l.enterprise_id WHERE l.enterprise_id = sqlc.arg(enterprise_id);

-- name: GetAuditLakeTables :many
-- The export's other tables, of its current generation.
SELECT t.name, t.metadata_location, t.through_at, t.through_id, t.last_error, t.last_success_at
FROM audit_lake_tables t JOIN audit_lakes l ON l.enterprise_id = t.enterprise_id AND l.generation = t.generation
WHERE t.enterprise_id = sqlc.arg(enterprise_id)
ORDER BY t.name;

-- name: SetAuditLake :exec
-- A new warehouse is a new table: the next generation, from the start.
-- An empty secret keeps the one set, and so does an empty catalog secret.
-- The catalog is synced again when it changes.
INSERT INTO audit_lakes AS l (enterprise_id, enabled, warehouse, region, endpoint, path_style, auth, access_key_id, secret,
  role_arn, audience, sts_endpoint, interval_minutes, mode, tables, kms_key, tenant_id, client_id, service_account,
  catalog, catalog_uri, catalog_warehouse, catalog_namespace, catalog_id, catalog_auth, catalog_secret, catalog_scope,
  created_by, created_at, updated_at)
VALUES (sqlc.arg(enterprise_id), sqlc.arg(enabled), sqlc.arg(warehouse), sqlc.arg(region), sqlc.arg(endpoint),
  sqlc.arg(path_style), sqlc.arg(auth), sqlc.arg(access_key_id), sqlc.arg(secret), sqlc.arg(role_arn), sqlc.arg(audience),
  sqlc.arg(sts_endpoint), sqlc.arg(interval_minutes), sqlc.arg(mode), sqlc.arg(tables)::text[], sqlc.arg(kms_key),
  sqlc.arg(tenant_id), sqlc.arg(client_id), sqlc.arg(service_account), sqlc.arg(catalog), sqlc.arg(catalog_uri),
  sqlc.arg(catalog_warehouse), sqlc.arg(catalog_namespace), sqlc.arg(catalog_id), sqlc.arg(catalog_auth),
  sqlc.arg(catalog_secret), sqlc.arg(catalog_scope), hagane_current_principal(), sqlc.arg(at), sqlc.arg(at))
ON CONFLICT (enterprise_id) DO UPDATE SET enabled = EXCLUDED.enabled, warehouse = EXCLUDED.warehouse,
  region = EXCLUDED.region, endpoint = EXCLUDED.endpoint, path_style = EXCLUDED.path_style, auth = EXCLUDED.auth,
  access_key_id = EXCLUDED.access_key_id, secret = CASE WHEN EXCLUDED.secret = '' THEN l.secret ELSE EXCLUDED.secret END,
  role_arn = EXCLUDED.role_arn, audience = EXCLUDED.audience, sts_endpoint = EXCLUDED.sts_endpoint,
  interval_minutes = EXCLUDED.interval_minutes, mode = EXCLUDED.mode, tables = EXCLUDED.tables,
  kms_key = EXCLUDED.kms_key, tenant_id = EXCLUDED.tenant_id, client_id = EXCLUDED.client_id,
  service_account = EXCLUDED.service_account, catalog = EXCLUDED.catalog, catalog_uri = EXCLUDED.catalog_uri,
  catalog_warehouse = EXCLUDED.catalog_warehouse, catalog_namespace = EXCLUDED.catalog_namespace,
  catalog_id = EXCLUDED.catalog_id, catalog_auth = EXCLUDED.catalog_auth,
  catalog_secret = CASE WHEN EXCLUDED.catalog_auth = '' THEN ''
    WHEN EXCLUDED.catalog_secret = '' THEN l.catalog_secret ELSE EXCLUDED.catalog_secret END,
  catalog_scope = EXCLUDED.catalog_scope,
  catalog_synced = CASE WHEN (l.catalog, l.catalog_uri, l.catalog_warehouse, l.catalog_namespace, l.catalog_id, l.warehouse)
    IS DISTINCT FROM (EXCLUDED.catalog, EXCLUDED.catalog_uri, EXCLUDED.catalog_warehouse, EXCLUDED.catalog_namespace,
    EXCLUDED.catalog_id, EXCLUDED.warehouse) THEN '' ELSE l.catalog_synced END,
  catalog_error = '',
  generation = CASE WHEN l.warehouse <> EXCLUDED.warehouse THEN l.generation + 1 ELSE l.generation END,
  metadata_location = CASE WHEN l.warehouse <> EXCLUDED.warehouse THEN NULL ELSE l.metadata_location END,
  through_seq = CASE WHEN l.warehouse <> EXCLUDED.warehouse THEN 0 ELSE l.through_seq END,
  last_error = '', last_attempt_at = NULL, updated_at = EXCLUDED.updated_at;

-- name: DisableAuditLake :execrows
UPDATE audit_lakes SET enabled = false, updated_at = sqlc.arg(at)
WHERE enterprise_id = sqlc.arg(enterprise_id) AND enabled;

-- name: AuditLakesDue :many
SELECT enterprise_id::uuid AS enterprise_id, slug::text AS slug, warehouse::text AS warehouse, region::text AS region,
  endpoint::text AS endpoint, path_style::boolean AS path_style, auth::text AS auth, access_key_id::text AS access_key_id,
  secret::text AS secret, role_arn::text AS role_arn, audience::text AS audience, sts_endpoint::text AS sts_endpoint,
  generation::int AS generation, metadata_location::text AS metadata_location, through_seq::bigint AS through_seq,
  mode::text AS mode, tables::text[] AS tables, kms_key::text AS kms_key, tenant_id::text AS tenant_id,
  client_id::text AS client_id, service_account::text AS service_account, catalog::text AS catalog,
  catalog_uri::text AS catalog_uri, catalog_warehouse::text AS catalog_warehouse,
  catalog_namespace::text AS catalog_namespace, catalog_id::text AS catalog_id, catalog_auth::text AS catalog_auth,
  catalog_secret::text AS catalog_secret, catalog_scope::text AS catalog_scope, catalog_synced::text AS catalog_synced
FROM hagane_audit_lakes_due(sqlc.arg(at)::timestamptz);

-- name: AuditLakeBatch :many
SELECT seq::bigint AS seq, at::timestamptz AS at, event::text AS event, operation::text AS operation,
  actor_id::uuid AS actor_id, actor_login::text AS actor_login, actor_kind::text AS actor_kind,
  on_behalf_of::uuid AS on_behalf_of, on_behalf_login::text AS on_behalf_login, credential_id::uuid AS credential_id,
  resource::text AS resource, approval_id::uuid AS approval_id, approved_by::uuid AS approved_by,
  approved_by_login::text AS approved_by_login, source_ip::text AS source_ip, user_agent::text AS user_agent,
  detail::jsonb AS detail, org_id::uuid AS org_id, org_login::text AS org_login, run::text AS run, hash::bytea AS hash,
  prev_hash::bytea AS prev_hash, pii_version::smallint AS pii_version, pii_shredded::smallint AS pii_shredded,
  pii_salts::bytea[] AS pii_salts, pii_commits::bytea[] AS pii_commits, pii_subjects::uuid[] AS pii_subjects, canonical::text AS canonical
FROM hagane_audit_lake_batch(sqlc.arg(enterprise_id)::uuid, sqlc.arg(after_seq)::bigint, sqlc.arg(lim)::int);

-- name: AuditLakeCommit :one
SELECT hagane_audit_lake_commit(sqlc.arg(enterprise_id)::uuid, sqlc.arg(generation)::int, sqlc.arg(old)::text,
  sqlc.arg(new)::text, sqlc.arg(through)::bigint, sqlc.arg(at)::timestamptz)::boolean AS ok;

-- name: AuditLakeResult :exec
SELECT hagane_audit_lake_result(sqlc.arg(enterprise_id)::uuid, sqlc.arg(generation)::int, sqlc.arg(err)::text,
  sqlc.arg(at)::timestamptz);

-- name: AuditLakeRewrites :many
SELECT shred_id::uuid AS shred_id, subject_id::uuid AS subject_id
FROM hagane_audit_lake_rewrites(sqlc.arg(enterprise_id)::uuid, sqlc.arg(generation)::int);

-- name: AuditLakeRewritten :exec
SELECT hagane_audit_lake_rewritten(sqlc.arg(enterprise_id)::uuid, sqlc.arg(shred_id)::uuid, sqlc.arg(at)::timestamptz);

-- ---- the other tables, the catalog (00850) ----

-- name: AuditLakeTables :many
SELECT name::text AS name, metadata_location::text AS metadata_location, through_at::timestamptz AS through_at,
  through_id::text AS through_id
FROM hagane_audit_lake_tables(sqlc.arg(enterprise_id)::uuid, sqlc.arg(generation)::int);

-- name: AuditLakeTableCommit :one
SELECT hagane_audit_lake_table_commit(sqlc.arg(enterprise_id)::uuid, sqlc.arg(generation)::int, sqlc.arg(name)::text,
  sqlc.arg(old)::text, sqlc.arg(new)::text, sqlc.arg(through_at)::timestamptz, sqlc.arg(through_id)::text,
  sqlc.arg(at)::timestamptz)::boolean AS ok;

-- name: AuditLakeTableResult :exec
SELECT hagane_audit_lake_table_result(sqlc.arg(enterprise_id)::uuid, sqlc.arg(generation)::int, sqlc.arg(name)::text,
  sqlc.arg(err)::text);

-- name: AuditLakeCatalogResult :exec
SELECT hagane_audit_lake_catalog_result(sqlc.arg(enterprise_id)::uuid, sqlc.arg(generation)::int, sqlc.arg(synced)::text,
  sqlc.arg(err)::text);

-- name: AuditLakeFindings :many
SELECT id::uuid AS id, raised_at::timestamptz AS raised_at, rule_id::text AS rule_id, severity::text AS severity,
  mode::text AS mode, state::text AS state, response::text AS response, group_key::text AS group_key,
  principal_id::uuid AS principal_id, principal_login::text AS principal_login, principal_kind::text AS principal_kind,
  on_behalf_of::uuid AS on_behalf_of, on_behalf_login::text AS on_behalf_login, credential_id::uuid AS credential_id,
  org_id::uuid AS org_id, org_login::text AS org_login, run::text AS run, source_ip::text AS source_ip,
  first_at::timestamptz AS first_at, last_at::timestamptz AS last_at, count::bigint AS count, evidence::jsonb AS evidence
FROM hagane_audit_lake_findings(sqlc.arg(enterprise_id)::uuid, sqlc.arg(after_at)::timestamptz, sqlc.arg(after_id)::uuid,
  sqlc.arg(until)::timestamptz, sqlc.arg(lim)::int);

-- name: AuditShreddedSubjects :one
SELECT hagane_audit_shredded_subjects(sqlc.arg(enterprise_id)::uuid)::uuid[] AS subjects;
