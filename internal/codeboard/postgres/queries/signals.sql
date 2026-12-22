-- Signals (migration 00016). Every query runs as the acting principal and,
-- for inbox access, the acting agent; RLS enforces both.

-- name: InsertSignal :one
INSERT INTO signals (org_id, scope_id, sender_principal, sender_agent, sender_session, target_kind, target_id,
                     reply_to, subject, body, attribution, expires_at)
VALUES (@org_id, @scope_id, @sender_principal, sqlc.narg('sender_agent'), sqlc.narg('sender_session'),
        @target_kind, sqlc.narg('target_id'), sqlc.narg('reply_to'), @subject, @body, @attribution,
        now() + make_interval(secs => @ttl_seconds::double precision))
RETURNING id, seq, created_at, expires_at;

-- name: FanOutSignal :one
SELECT cb_signal_fan_out(@id::uuid)::integer AS deliveries;

-- name: GetSignalForReply :one
-- A signal the caller can read (it sent it or received it).
SELECT id, scope_id, sender_principal, sender_agent, sender_session FROM signals WHERE id = @id;

-- name: PrincipalByHandle :one
-- Handles belong to an organization: an active member's handle there.
SELECT p.id FROM org_members om JOIN principals p ON p.id = om.principal_id
WHERE om.org_id = @org_id AND om.handle = @handle AND om.status = 'active' AND p.disabled_at IS NULL;

-- name: LiveAgentsByHandle :many
-- Live agents in an organization of a person with a name there, among
-- those the caller can see.
SELECT a.id, a.serial FROM agents a
JOIN org_members om ON om.org_id = a.org_id AND om.principal_id = a.principal_id
WHERE a.org_id = @org_id AND om.handle = @handle AND a.name = @name AND a.retired_at IS NULL;

-- name: OwnLiveAgentsByName :many
SELECT id, serial FROM agents
WHERE principal_id = cb_principal() AND org_id = @org_id AND name = @name AND retired_at IS NULL;

-- name: Inbox :many
-- The acting agent's deliveries after a cursor, oldest first. A delivery
-- addressed to one session is included only for that session unless
-- all_sessions is set.
SELECT d.seq, d.signal_id, d.session_id, d.delivered_at, d.acked_at,
       s.subject, s.body, s.target_kind, s.reply_to, s.created_at, s.expires_at, sc.path AS scope_path,
       s.sender_principal, s.sender_agent, s.sender_session,
       spm.handle AS sender_handle, sp.display_name AS sender_name, sa.name AS sender_agent_name, sa.serial AS sender_agent_serial
FROM signal_deliveries d
JOIN signals s ON s.id = d.signal_id
JOIN scopes sc ON sc.id = s.scope_id
JOIN principals sp ON sp.id = s.sender_principal
LEFT JOIN org_members spm ON spm.org_id = s.org_id AND spm.principal_id = s.sender_principal
LEFT JOIN agents sa ON sa.id = s.sender_agent
WHERE d.agent_id = cb_agent() AND d.principal_id = cb_principal()
  AND d.seq > @after
  AND (@include_acked::boolean OR d.acked_at IS NULL)
  AND s.expires_at > now()
  AND (@all_sessions::boolean OR d.session_id IS NULL OR d.session_id = sqlc.narg('session_id')::uuid)
ORDER BY d.seq
LIMIT @max_rows;

-- name: AckDeliveries :many
UPDATE signal_deliveries SET acked_at = now()
WHERE agent_id = cb_agent() AND principal_id = cb_principal() AND signal_id = ANY(@ids::uuid[]) AND acked_at IS NULL
RETURNING signal_id;

-- name: DeliveryStatus :many
-- For the sender: who received a signal and who acknowledged it.
SELECT d.agent_id, a.name, a.serial, om.handle, d.delivered_at, d.acked_at
FROM signal_deliveries d
JOIN signals s ON s.id = d.signal_id
LEFT JOIN org_members om ON om.org_id = s.org_id AND om.principal_id = d.principal_id
LEFT JOIN agents a ON a.id = d.agent_id
WHERE d.signal_id = @signal_id
ORDER BY d.delivered_at;

-- name: PortalDeliveries :many
-- Delivery status of the caller's own agents for a signed-in browser
-- session (migration 00026): metadata only, never a subject or body.
SELECT seq::bigint, signal_id::uuid, agent_id::uuid, agent_name::text, agent_serial::text, principal_handle::text,
       to_session::boolean, target_kind::text, scope_path::text, sender_name::text, sender_handle::text,
       sender_agent_name::text, sender_agent_serial::text, sender_agent::uuid, delivered_at::timestamptz,
       acked::boolean, acked_at::timestamptz, expires_at::timestamptz
FROM cb_portal_deliveries(@after_seq::bigint, @before_seq::bigint, @max_rows::integer);
