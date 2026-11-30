-- Agents, sessions and presence (docs/decisions/client-identity.md). Every
-- query runs as the acting principal, and the agent writes also as the
-- acting agent (app.agent_id); RLS enforces both.

-- name: ClaimMemberHandle :one
-- The acting principal's handle in an organization it is an active member
-- of, claimed from base when it has none there.
SELECT cb_claim_member_handle(@org_id::uuid, @base::text)::text AS handle;

-- name: AgentByCredential :one
-- The nil UUID when the hash matches no agent of the acting principal.
SELECT coalesce(cb_agent_by_credential(@hash::bytea), '00000000-0000-0000-0000-000000000000'::uuid)::uuid AS id;

-- name: InsertAgent :one
INSERT INTO agents (principal_id, org_id, name, credential_hash, ephemeral, repo, branch)
VALUES (@principal_id, @org_id, @name, @credential_hash, @ephemeral, sqlc.narg('repo'), sqlc.narg('branch'))
RETURNING id, principal_id, org_id, name, serial, ephemeral, repo, branch, created_at, last_seen_at, retired_at;

-- name: GetAgent :one
-- The person part of the handle is read in the agent's organization.
SELECT a.id, a.principal_id, a.org_id, a.name, a.serial, a.ephemeral, a.repo, a.branch, a.created_at, a.last_seen_at,
       a.retired_at, om.handle AS principal_handle, p.display_name AS principal_name
FROM agents a JOIN principals p ON p.id = a.principal_id
LEFT JOIN org_members om ON om.org_id = a.org_id AND om.principal_id = a.principal_id
WHERE a.id = @id;

-- name: LiveAgentNameTaken :one
SELECT EXISTS (SELECT 1 FROM agents WHERE principal_id = @principal_id AND name = @name AND retired_at IS NULL);

-- name: TouchAgent :exec
UPDATE agents SET last_seen_at = now(),
    repo = coalesce(sqlc.narg('repo'), repo), branch = coalesce(sqlc.narg('branch'), branch)
WHERE id = @id AND retired_at IS NULL;

-- name: RotateAgentCredential :execrows
UPDATE agents SET credential_hash = @credential_hash, credential_rotated_at = now()
WHERE id = @id AND retired_at IS NULL;

-- name: RetireAgent :execrows
UPDATE agents SET retired_at = now() WHERE id = @id AND retired_at IS NULL;

-- name: ListOwnAgents :many
SELECT a.id, a.org_id, a.name, a.serial, a.ephemeral, a.repo, a.branch, a.created_at, a.last_seen_at, a.retired_at,
       om.handle AS principal_handle,
       (SELECT count(*) FROM agent_sessions s WHERE s.agent_id = a.id AND s.ended_at IS NULL
            AND s.last_seen_at > now() - make_interval(secs => @session_ttl_seconds::double precision))::bigint AS live_sessions
FROM agents a
LEFT JOIN org_members om ON om.org_id = a.org_id AND om.principal_id = a.principal_id
WHERE a.principal_id = cb_principal() AND (@include_retired::boolean OR a.retired_at IS NULL)
ORDER BY a.last_seen_at DESC
LIMIT @max_rows;

-- name: ListAgentsInScope :many
-- Agents present in one scope. RLS hides the scope's presence rows from a
-- caller who cannot read it, so this returns nothing for them.
SELECT a.id, a.principal_id, a.name, a.serial, a.repo, a.branch, a.last_seen_at, om.handle AS principal_handle,
       p.display_name AS principal_name,
       (SELECT count(*) FROM agent_sessions s WHERE s.agent_id = a.id AND s.ended_at IS NULL
            AND s.last_seen_at > now() - make_interval(secs => @session_ttl_seconds::double precision))::bigint AS live_sessions
FROM agent_presence ap
JOIN agents a ON a.id = ap.agent_id
JOIN principals p ON p.id = a.principal_id
LEFT JOIN org_members om ON om.org_id = ap.org_id AND om.principal_id = a.principal_id
WHERE ap.scope_id = @scope_id AND a.retired_at IS NULL
  AND (@include_idle::boolean OR a.last_seen_at > now() - make_interval(secs => @idle_seconds::double precision))
ORDER BY a.last_seen_at DESC
LIMIT @max_rows;

-- name: StartAgentSession :one
INSERT INTO agent_sessions (agent_id, principal_id) VALUES (@agent_id, @principal_id)
RETURNING id, started_at;

-- name: GetAgentSession :one
SELECT id, agent_id, started_at, last_seen_at, ended_at FROM agent_sessions WHERE id = @id;

-- name: TouchAgentSession :execrows
-- Extends a live session. One that has been quiet longer than the TTL is
-- not extended (it is ended by EndStaleAgentSessions or the next check).
UPDATE agent_sessions SET last_seen_at = now()
WHERE id = @id AND agent_id = @agent_id AND ended_at IS NULL
  AND last_seen_at > now() - make_interval(secs => @session_ttl_seconds::double precision);

-- name: EndAgentSession :execrows
UPDATE agent_sessions SET ended_at = now() WHERE id = @id AND agent_id = @agent_id AND ended_at IS NULL;

-- name: CountLiveAgentSessions :one
SELECT count(*)::bigint FROM agent_sessions
WHERE agent_id = @agent_id AND ended_at IS NULL
  AND last_seen_at > now() - make_interval(secs => @session_ttl_seconds::double precision);

-- name: UpsertAgentPresence :exec
INSERT INTO agent_presence (agent_id, principal_id, org_id, scope_id)
VALUES (@agent_id, @principal_id, @org_id, @scope_id)
ON CONFLICT (agent_id, scope_id) DO UPDATE SET last_seen_at = now();

-- name: SweepAgents :one
SELECT cb_sweep_agents(make_interval(secs => @retire_after_seconds::double precision))::jsonb AS result;

-- name: AgentStats :one
SELECT cb_agent_stats()::jsonb AS result;

-- name: LastRetiredWithName :one
-- When the principal's most recent retired agent with this name retired,
-- for the retirement review (a worktree coming back as a new agent).
SELECT coalesce(max(retired_at), 'epoch'::timestamptz)::timestamptz AS retired_at FROM agents
WHERE principal_id = cb_principal() AND name = @name AND retired_at IS NOT NULL;
