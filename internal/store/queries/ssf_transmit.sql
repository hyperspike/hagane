-- Hagane as an OpenID Shared Signals transmitter (00624,
-- docs/design/step-up-ssf-dbsc.md §2, Transmitting). The owner's queries run with a
-- principal (the enterprise.ssf.* policies); the stream management API's
-- and the worker's without one (the _service policies), always naming the
-- receiver or the enterprise they're for.

-- ---- receivers ----

-- name: ListSSFTxReceivers :many
SELECT id, name, audience, signing_alg, created_at, coalesce(last_used_at, 'epoch')::timestamptz AS last_used_at,
  coalesce(token_revoked_at, 'epoch')::timestamptz AS token_revoked_at, token_revoked_reason
FROM ssf_tx_receivers WHERE enterprise_id = sqlc.arg(enterprise_id)
ORDER BY lower(name), id;

-- name: CreateSSFTxReceiver :exec
INSERT INTO ssf_tx_receivers (id, enterprise_id, name, token_hash, audience, signing_alg, created_by, created_at)
VALUES (sqlc.arg(id), sqlc.arg(enterprise_id), sqlc.arg(name), sqlc.arg(token_hash), sqlc.arg(audience), sqlc.arg(signing_alg),
  hagane_current_principal(), sqlc.arg(at));

-- name: SetSSFTxReceiverAlg :one
-- The algorithm a receiver's SETs are signed with from now on (00646).
UPDATE ssf_tx_receivers SET signing_alg = sqlc.arg(signing_alg) WHERE id = sqlc.arg(id) AND enterprise_id = sqlc.arg(enterprise_id)
RETURNING name;

-- name: DeleteSSFTxReceiver :one
DELETE FROM ssf_tx_receivers WHERE id = sqlc.arg(id) AND enterprise_id = sqlc.arg(enterprise_id)
RETURNING name;

-- name: SSFTxAuthenticate :one
-- The receiver a live bearer token is, noting that it was used.
UPDATE ssf_tx_receivers SET last_used_at = sqlc.arg(at)::timestamptz
WHERE token_hash = sqlc.arg(token_hash) AND token_revoked_at IS NULL
RETURNING id, enterprise_id, audience, signing_alg;

-- name: SSFTxAuthenticateReadOnly :one
-- SSFTxAuthenticate while the database is read-only: not noted.
SELECT id, enterprise_id, audience, signing_alg FROM ssf_tx_receivers
WHERE token_hash = sqlc.arg(token_hash) AND token_revoked_at IS NULL;

-- name: RotateSSFTxReceiverToken :one
-- An owner's new token for a receiver: the old one stops working, and a
-- revoked one is live again as the new.
UPDATE ssf_tx_receivers SET token_hash = sqlc.arg(token_hash), token_revoked_at = NULL, token_revoked_reason = ''
WHERE id = sqlc.arg(id) AND enterprise_id = sqlc.arg(enterprise_id)
RETURNING name;

-- name: LiveSSFReceiverIDs :many
-- The receivers whose live tokens are among these hashes.
SELECT r.id::uuid AS id, r.token_hash::bytea AS token_hash, r.enterprise_id::uuid AS enterprise_id
FROM hagane_live_ssf_receiver_ids(sqlc.arg(hashes)::bytea[]) AS r;

-- name: FindingRevokeSSFToken :one
SELECT hagane_finding_revoke_ssf_token(sqlc.arg(id)::uuid, sqlc.arg(receiver_id)::uuid, sqlc.arg(at)::timestamptz)::text AS done;

-- ---- streams ----

-- name: ListSSFTxStreams :many
-- An enterprise's streams, or a receiver's, or one of them.
SELECT s.id, s.receiver_id, s.description, s.delivery, s.endpoint_url, s.events_requested, s.status, s.status_reason,
  s.status_by, coalesce((SELECT p.login FROM principals p WHERE p.id = s.status_by_principal), '')::text AS status_by_login,
  s.include_email, s.created_at, s.updated_at, s.last_error, coalesce(s.last_attempt_at, 'epoch')::timestamptz AS last_attempt_at,
  coalesce(s.last_success_at, 'epoch')::timestamptz AS last_success_at, r.audience,
  (SELECT count(*) FROM ssf_tx_events e WHERE e.stream_id = s.id)::bigint AS queued
FROM ssf_tx_streams s JOIN ssf_tx_receivers r ON r.id = s.receiver_id
WHERE s.enterprise_id = sqlc.arg(enterprise_id)
  AND (sqlc.narg(receiver_id)::uuid IS NULL OR s.receiver_id = sqlc.narg(receiver_id)::uuid)
  AND (sqlc.narg(id)::uuid IS NULL OR s.id = sqlc.narg(id)::uuid)
ORDER BY s.created_at, s.id;

-- name: CountSSFTxStreams :one
SELECT count(*)::int FROM ssf_tx_streams WHERE receiver_id = sqlc.arg(receiver_id);

-- name: CreateSSFTxStream :exec
-- A new stream starts at the head of the enterprise's audit log.
-- include_email is an owner's choice: false for a receiver's.
INSERT INTO ssf_tx_streams (id, receiver_id, enterprise_id, description, delivery, endpoint_url, authorization_header,
  events_requested, include_email, delivered_seq, created_at, updated_at)
VALUES (sqlc.arg(id), sqlc.arg(receiver_id), sqlc.arg(enterprise_id), sqlc.arg(description), sqlc.arg(delivery),
  sqlc.arg(endpoint_url), sqlc.arg(authorization_header), sqlc.arg(events_requested)::text[], sqlc.arg(include_email),
  hagane_ssf_tx_head(sqlc.arg(enterprise_id)), sqlc.arg(at), sqlc.arg(at));

-- name: UpdateSSFTxStream :execrows
-- What the receiver supplies; a change of delivery ends any wait.
UPDATE ssf_tx_streams SET description = sqlc.arg(description), delivery = sqlc.arg(delivery),
  endpoint_url = sqlc.arg(endpoint_url), authorization_header = sqlc.arg(authorization_header),
  events_requested = sqlc.arg(events_requested)::text[], updated_at = sqlc.arg(at),
  retry_after = NULL, retry_wait = NULL, last_error = ''
WHERE id = sqlc.arg(id) AND receiver_id = sqlc.arg(receiver_id) AND enterprise_id = sqlc.arg(enterprise_id);

-- name: SetSSFTxStreamStatus :execrows
-- A receiver's change (receiver_id set) or an owner's (by, the owner; nil
-- when the owner isn't a principal). A receiver can't change a status an
-- owner paused or disabled: 0 rows.
UPDATE ssf_tx_streams SET status = sqlc.arg(status), status_reason = sqlc.arg(reason), updated_at = sqlc.arg(at),
  retry_after = NULL, retry_wait = NULL,
  status_by = CASE WHEN sqlc.narg(receiver_id)::uuid IS NULL THEN 'owner' ELSE 'receiver' END,
  status_by_principal = CASE WHEN sqlc.narg(receiver_id)::uuid IS NULL THEN sqlc.narg(by)::uuid END
WHERE id = sqlc.arg(id) AND enterprise_id = sqlc.arg(enterprise_id)
  AND (sqlc.narg(receiver_id)::uuid IS NULL
    OR (receiver_id = sqlc.narg(receiver_id)::uuid AND NOT (status_by = 'owner' AND status <> 'enabled')));

-- name: SetSSFTxStreamIncludeEmail :execrows
-- An owner's choice of whether SETs name the person's address too.
UPDATE ssf_tx_streams SET include_email = sqlc.arg(include_email), updated_at = sqlc.arg(at)
WHERE id = sqlc.arg(id) AND enterprise_id = sqlc.arg(enterprise_id);

-- name: DropSSFTxQueue :exec
-- A disabled stream holds nothing.
DELETE FROM ssf_tx_events WHERE stream_id = sqlc.arg(stream_id) AND enterprise_id = sqlc.arg(enterprise_id);

-- name: DeleteSSFTxStream :execrows
DELETE FROM ssf_tx_streams WHERE id = sqlc.arg(id) AND enterprise_id = sqlc.arg(enterprise_id)
  AND (sqlc.narg(receiver_id)::uuid IS NULL OR receiver_id = sqlc.narg(receiver_id)::uuid);

-- name: SSFTxRequestVerification :one
-- Notes a verification request, unless the last was within min_interval.
UPDATE ssf_tx_streams SET verify_requested_at = sqlc.arg(at)::timestamptz
WHERE id = sqlc.arg(id) AND receiver_id = sqlc.arg(receiver_id)
  AND (verify_requested_at IS NULL OR verify_requested_at <= sqlc.arg(at)::timestamptz - make_interval(secs => sqlc.arg(min_seconds)::int))
RETURNING id;

-- ---- subjects ----

-- name: SSFTxSubject :one
-- The enterprise's person a subject names: by id (iss_sub) or address.
SELECT coalesce(hagane_ssf_tx_subject(sqlc.arg(enterprise_id)::uuid, sqlc.arg(kind)::text, sqlc.arg(value)::text),
  '00000000-0000-0000-0000-000000000000')::uuid AS id;

-- name: SSFTxExclude :exec
INSERT INTO ssf_tx_excluded (stream_id, principal_id, enterprise_id)
VALUES (sqlc.arg(stream_id), sqlc.arg(principal_id), sqlc.arg(enterprise_id))
ON CONFLICT DO NOTHING;

-- name: SSFTxInclude :exec
DELETE FROM ssf_tx_excluded WHERE stream_id = sqlc.arg(stream_id) AND principal_id = sqlc.arg(principal_id);

-- ---- the queue ----

-- name: SSFTxQueue :exec
INSERT INTO ssf_tx_events (stream_id, enterprise_id, jti, event, set, created_at)
VALUES (sqlc.arg(stream_id), sqlc.arg(enterprise_id), sqlc.arg(jti), sqlc.arg(event), sqlc.arg(set), sqlc.arg(at));

-- name: SSFTxPending :many
SELECT id, jti, event, set FROM ssf_tx_events WHERE stream_id = sqlc.arg(stream_id)
ORDER BY id LIMIT sqlc.arg(lim);

-- name: SSFTxAck :execrows
DELETE FROM ssf_tx_events WHERE stream_id = sqlc.arg(stream_id) AND jti = ANY(sqlc.arg(jtis)::text[]);

-- name: SSFTxDropEvent :exec
DELETE FROM ssf_tx_events WHERE id = sqlc.arg(id);

-- name: SSFTxExpire :execrows
-- SETs nobody took within 7 days: a receiver refuses older ones anyway.
DELETE FROM ssf_tx_events WHERE created_at < sqlc.arg(before);

-- ---- the worker's ----

-- name: SSFTxAllStreams :many
SELECT s.id, s.enterprise_id, s.delivery, s.endpoint_url, s.authorization_header, s.events_requested, s.status,
  s.include_email, coalesce(s.retry_after, 'epoch')::timestamptz AS retry_after, r.audience, r.signing_alg
FROM ssf_tx_streams s JOIN ssf_tx_receivers r ON r.id = s.receiver_id
ORDER BY s.id;

-- name: SSFTxWindow :one
SELECT coalesce(enterprise_id, '00000000-0000-0000-0000-000000000000')::uuid AS enterprise_id,
  coalesce(from_seq, 0)::bigint AS from_seq, coalesce(through, 0)::bigint AS through
FROM hagane_ssf_tx_window(sqlc.arg(id)::uuid, sqlc.arg(lim)::int);

-- name: SSFTxBatch :many
SELECT seq::bigint AS seq, at::timestamptz AS at, event::text AS event, operation::text AS operation,
  actor_kind::text AS actor_kind, detail::jsonb AS detail, in_org::boolean AS in_org,
  coalesce(principal_id, '00000000-0000-0000-0000-000000000000')::uuid AS principal_id, email::text AS email,
  credential_kind::text AS credential_kind, severity::text AS severity, rule::text AS rule, excluded::boolean AS excluded,
  coalesce(finding_id, '00000000-0000-0000-0000-000000000000')::uuid AS finding_id
FROM hagane_ssf_tx_batch(sqlc.arg(id)::uuid, sqlc.arg(from_seq)::bigint, sqlc.arg(through)::bigint);

-- name: SSFTxRisk :many
-- What a stream knows of a person's risk (00645): their findings' levels,
-- and the level it last told; no row, nothing yet.
SELECT findings, told FROM ssf_tx_risk WHERE stream_id = sqlc.arg(stream_id) AND principal_id = sqlc.arg(principal_id);

-- name: SSFTxSetRisk :exec
INSERT INTO ssf_tx_risk (stream_id, principal_id, enterprise_id, findings, told)
VALUES (sqlc.arg(stream_id), sqlc.arg(principal_id), sqlc.arg(enterprise_id), sqlc.arg(findings)::jsonb, sqlc.arg(told))
ON CONFLICT (stream_id, principal_id) DO UPDATE SET findings = excluded.findings, told = excluded.told;

-- name: SSFTxAdvance :exec
UPDATE ssf_tx_streams SET delivered_seq = greatest(delivered_seq, sqlc.arg(through)::bigint) WHERE id = sqlc.arg(id);

-- name: SSFTxPushResult :exec
-- A push's outcome: on success the wait ends; on failure it doubles, from
-- 10 seconds to 15 minutes.
UPDATE ssf_tx_streams SET last_attempt_at = sqlc.arg(at)::timestamptz,
  last_error = left(sqlc.arg(err)::text, 1000),
  last_success_at = CASE WHEN sqlc.arg(ok)::boolean THEN sqlc.arg(at)::timestamptz ELSE last_success_at END,
  retry_wait = CASE WHEN sqlc.arg(ok)::boolean THEN NULL
    ELSE least(coalesce(retry_wait * 2, interval '10 seconds'), interval '15 minutes') END,
  retry_after = CASE WHEN sqlc.arg(ok)::boolean THEN NULL
    ELSE sqlc.arg(at)::timestamptz + least(coalesce(retry_wait * 2, interval '10 seconds'), interval '15 minutes') END
WHERE id = sqlc.arg(id);
