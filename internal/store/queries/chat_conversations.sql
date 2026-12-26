-- Chat, CH2 (00184, docs/design/chat.md): conversations of any kind.

-- name: ChatConversation :one
-- Conversation c as the caller may see it (hagane_chat_conversation).
-- Zero ids and the epoch stand for none.
SELECT id::uuid AS id, kind::text AS kind, coalesce(org_id, '00000000-0000-0000-0000-000000000000')::uuid AS org_id,
  coalesce(repo_id, '00000000-0000-0000-0000-000000000000')::uuid AS repo_id,
  coalesce(issue_id, '00000000-0000-0000-0000-000000000000')::uuid AS issue_id,
  coalesce(team_id, '00000000-0000-0000-0000-000000000000')::uuid AS team_id,
  name::text AS name, topic::text AS topic, private::boolean AS private, last_pos::bigint AS last_pos,
  created_at::timestamptz AS created_at, coalesce(archived_at, 'epoch')::timestamptz AS archived_at,
  reads::boolean AS reads, access::text AS access, manages::boolean AS manages
FROM hagane_chat_conversation(sqlc.arg(id)::uuid);

-- name: ChatAccess :one
SELECT hagane_chat_access(sqlc.arg(conversation)::uuid)::text AS access;

-- name: ChatConversationDetail :one
-- What a conversation's page shows beyond its row, as the caller reads it:
-- names, its last message's time, the caller's marker and role, and how
-- many members it has.
SELECT coalesce((SELECT o.login FROM orgs o WHERE o.id = sqlc.narg(org)::uuid), '')::text AS org,
  coalesce((SELECT t.slug FROM teams t WHERE t.id = sqlc.narg(team)::uuid AND t.deleted_at IS NULL), '')::text AS team,
  coalesce((SELECT o.login || '/' || r.name FROM repos r JOIN orgs o ON o.id = r.org_id
    WHERE r.id = sqlc.narg(repo)::uuid AND r.deleted_at IS NULL), '')::text AS repository,
  coalesce((SELECT i.number FROM issues i WHERE i.id = sqlc.narg(issue)::uuid), 0)::bigint AS issue_number,
  coalesce((SELECT l.created_at FROM chat_messages l JOIN conversations v ON v.id = l.conversation_id AND l.pos = v.last_pos
    WHERE v.id = sqlc.arg(conversation)::uuid), 'epoch')::timestamptz AS last_message_at,
  coalesce((SELECT r.pos FROM chat_read_markers r WHERE r.conversation_id = sqlc.arg(conversation)::uuid
    AND r.principal_id = hagane_current_principal()), 0)::bigint AS read_pos,
  coalesce((SELECT m.role FROM conversation_members m WHERE m.conversation_id = sqlc.arg(conversation)::uuid
    AND m.principal_id = hagane_current_principal()), '')::text AS role,
  (SELECT count(*) FROM conversation_members m WHERE m.conversation_id = sqlc.arg(conversation)::uuid)::int AS members,
  coalesce((SELECT m.muted FROM conversation_members m WHERE m.conversation_id = sqlc.arg(conversation)::uuid
    AND m.principal_id = hagane_current_principal()), false)::boolean AS muted;

-- name: ChatMyConversations :many
-- The conversations the caller is a member of and reads, most recently
-- active first, after the cursor's (active_at, id).
SELECT v.id, v.kind, v.org_id, v.team_id, v.repo_id, v.name, v.topic, v.private, v.last_pos, v.created_at, v.archived_at,
  m.role, coalesce(o.login, '')::text AS org, coalesce(t.slug, '')::text AS team,
  coalesce(rd.pos, 0)::bigint AS read_pos, l.created_at AS last_message_at,
  coalesce(l.created_at, m.joined_at)::timestamptz AS active_at,
  (SELECT count(*) FROM conversation_members x WHERE x.conversation_id = v.id)::int AS members
FROM conversation_members m
JOIN conversations v ON v.id = m.conversation_id AND v.deleted_at IS NULL
LEFT JOIN orgs o ON o.id = v.org_id
LEFT JOIN teams t ON t.id = v.team_id AND t.deleted_at IS NULL
LEFT JOIN chat_read_markers rd ON rd.conversation_id = v.id AND rd.principal_id = m.principal_id
LEFT JOIN chat_messages l ON l.conversation_id = v.id AND l.pos = v.last_pos
WHERE m.principal_id = hagane_current_principal()
  AND (sqlc.narg(before_at)::timestamptz IS NULL
    OR (coalesce(l.created_at, m.joined_at), v.id) < (sqlc.narg(before_at)::timestamptz, sqlc.narg(before_id)::uuid))
ORDER BY active_at DESC, v.id DESC
LIMIT sqlc.arg(lim)::int;

-- name: ChatCreateChannel :one
SELECT v.id FROM hagane_chat_create_channel(sqlc.arg(org)::uuid, sqlc.arg(team)::text, sqlc.arg(name)::text, sqlc.arg(topic)::text,
  sqlc.arg(private)::boolean, sqlc.arg(repo)::text, sqlc.arg(at)::timestamptz) v;

-- name: ChatUpdateChannel :one
-- Nulls change nothing; what the channel was comes back.
SELECT v.name, v.topic, v.private, v.repo_id, v.archived_at FROM hagane_chat_update_channel(sqlc.arg(id)::uuid, sqlc.narg(name)::text,
  sqlc.narg(topic)::text, sqlc.narg(private)::boolean, sqlc.narg(repo)::text, sqlc.narg(archived)::boolean, sqlc.arg(at)::timestamptz) v;

-- name: ChatDeleteChannel :exec
SELECT hagane_chat_delete_channel(sqlc.arg(id)::uuid, sqlc.arg(at)::timestamptz);

-- name: ChatSetMember :one
SELECT hagane_chat_set_member(sqlc.arg(id)::uuid, sqlc.arg(principal)::uuid, sqlc.arg(role)::text, sqlc.arg(at)::timestamptz)::text AS was;

-- name: ChatRemoveMember :one
SELECT hagane_chat_remove_member(sqlc.arg(id)::uuid, sqlc.arg(principal)::uuid)::boolean AS was;

-- name: ChatMembers :many
-- A conversation's members, as its readers see them: admins first.
SELECT m.principal_id, m.role, m.joined_at FROM conversation_members m
WHERE m.conversation_id = sqlc.arg(id)::uuid
ORDER BY m.role = 'admin' DESC, m.joined_at, m.principal_id LIMIT 1000;

-- name: ChatInvite :one
SELECT x.id, x.conversation_id, x.invitee_id, x.inviter_id, x.role, x.state, x.created_at, x.expires_at
FROM hagane_chat_invite(sqlc.arg(id)::uuid, sqlc.arg(principal)::uuid, sqlc.arg(role)::text, sqlc.arg(at)::timestamptz) x;

-- name: ChatWithdrawInvitation :one
SELECT x.id, x.conversation_id, x.invitee_id, x.inviter_id, x.role, x.state, x.created_at, x.expires_at
FROM hagane_chat_withdraw_invitation(sqlc.arg(id)::uuid, sqlc.arg(at)::timestamptz) x;

-- name: ChatAnswerInvitation :one
SELECT x.id, x.conversation_id, x.invitee_id, x.inviter_id, x.role, x.state, x.created_at, x.expires_at
FROM hagane_chat_answer_invitation(sqlc.arg(id)::uuid, sqlc.arg(accept)::boolean, sqlc.arg(at)::timestamptz) x;

-- name: ChatConversationInvitations :many
-- A conversation's invitations, as its managers who read it see them; a
-- declined or expired one only as not accepted.
SELECT x.id, x.invitee_id, x.inviter_id, x.role,
  CASE WHEN x.state = 'declined' OR (x.state = 'pending' AND x.expires_at <= sqlc.arg(at)::timestamptz) THEN 'not_accepted'
    ELSE x.state END::text AS state,
  x.created_at, x.expires_at
FROM chat_invitations x WHERE x.conversation_id = sqlc.arg(id)::uuid
ORDER BY x.created_at DESC LIMIT 100;

-- name: ChatMyInvitations :many
SELECT id::uuid AS id, conversation_id::uuid AS conversation_id, kind::text AS kind, org::text AS org, team::text AS team,
  name::text AS name, topic::text AS topic, coalesce(inviter_id, '00000000-0000-0000-0000-000000000000')::uuid AS inviter_id,
  role::text AS role, created_at::timestamptz AS created_at, expires_at::timestamptz AS expires_at
FROM hagane_chat_my_invitations(sqlc.arg(at)::timestamptz);

-- name: ChatOrgChannels :many
SELECT id::uuid AS id, team::text AS team, name::text AS name, topic::text AS topic, private::boolean AS private,
  coalesce(archived_at, 'epoch')::timestamptz AS archived_at, created_at::timestamptz AS created_at, last_pos::bigint AS last_pos,
  members::int AS members, role::text AS role, reads::boolean AS reads, access::text AS access, manages::boolean AS manages
FROM hagane_chat_org_channels(sqlc.arg(org)::uuid);
