-- Chat, CH3 (00185, docs/design/chat.md): direct conversations, invitations
-- to them, who may message you, and blocking.

-- name: ChatStartDirect :one
SELECT d.id::uuid AS id, d.existing::boolean AS existing
FROM hagane_chat_start_direct(sqlc.arg(people)::uuid[], sqlc.arg(at)::timestamptz) d;

-- name: ChatDirectAdd :one
-- The invitation, or the zero id when they joined at once.
SELECT coalesce(d.invitation, '00000000-0000-0000-0000-000000000000')::uuid AS invitation
FROM hagane_chat_direct_add(sqlc.arg(conversation)::uuid, sqlc.arg(principal)::uuid, sqlc.arg(at)::timestamptz) d;

-- name: ChatDirectAnswer :one
SELECT x.id, x.conversation_id, x.state FROM hagane_chat_direct_answer(sqlc.arg(id)::uuid, sqlc.arg(accept)::boolean,
  sqlc.arg(at)::timestamptz) x;

-- name: ChatDirectWithdraw :one
SELECT x.id, x.conversation_id, x.invitee_id FROM hagane_chat_direct_withdraw(sqlc.arg(id)::uuid, sqlc.arg(at)::timestamptz) x;

-- name: ChatDirectLeave :one
SELECT hagane_chat_direct_leave(sqlc.arg(conversation)::uuid, sqlc.arg(at)::timestamptz)::boolean AS was;

-- name: ChatDirectInvitations :many
SELECT id::uuid AS id, conversation_id::uuid AS conversation_id,
  coalesce(inviter_id, '00000000-0000-0000-0000-000000000000')::uuid AS inviter_id,
  created_at::timestamptz AS created_at, expires_at::timestamptz AS expires_at, members::uuid[] AS members
FROM hagane_chat_direct_invitations(sqlc.arg(at)::timestamptz);

-- name: ChatDirectPending :many
SELECT id::uuid AS id, invitee_id::uuid AS invitee_id,
  coalesce(inviter_id, '00000000-0000-0000-0000-000000000000')::uuid AS inviter_id,
  created_at::timestamptz AS created_at, expires_at::timestamptz AS expires_at
FROM hagane_chat_direct_pending(sqlc.arg(conversation)::uuid, sqlc.arg(at)::timestamptz);

-- name: ChatDirectMembers :many
-- Direct conversations' members, as their readers see them, by when they
-- joined.
SELECT m.conversation_id, m.principal_id FROM conversation_members m
WHERE m.conversation_id = ANY(sqlc.arg(conversations)::uuid[])
ORDER BY m.conversation_id, m.joined_at, m.principal_id;

-- name: ChatBlocks :many
-- The people the caller blocked, most recent first.
SELECT k.blocked_id, k.created_at FROM chat_blocks k
WHERE k.blocker_id = hagane_current_principal()
ORDER BY k.created_at DESC, k.blocked_id LIMIT 1000;

-- name: ChatBlock :one
SELECT hagane_chat_block(sqlc.arg(principal)::uuid, sqlc.arg(at)::timestamptz)::boolean AS added;

-- name: ChatUnblock :one
SELECT hagane_chat_unblock(sqlc.arg(principal)::uuid)::boolean AS was;

-- name: ChatDirectFrom :one
SELECT coalesce((SELECT s.direct_from FROM chat_user_settings s WHERE s.principal_id = hagane_current_principal()), 'orgs')::text AS direct_from;

-- name: SetChatDirectFrom :exec
-- Who may message the caller directly. Its other settings keep their
-- defaults when it has none yet.
INSERT INTO chat_user_settings (principal_id, direct_from, updated_at)
VALUES (hagane_current_principal(), sqlc.arg(direct_from)::text, sqlc.arg(at)::timestamptz)
ON CONFLICT (principal_id) DO UPDATE SET direct_from = EXCLUDED.direct_from, updated_at = EXCLUDED.updated_at;

-- name: ChatOrgOutsideDirect :one
SELECT chat_outside_direct FROM orgs WHERE id = sqlc.arg(org)::uuid;

-- name: SetOrgChatOutsideDirect :one
SELECT hagane_set_org_chat_outside_direct(sqlc.arg(org_id)::uuid, sqlc.arg(allowed)::boolean)::boolean AS was;

-- name: ChatOrgPrivateTasks :one
SELECT chat_private_channel_tasks FROM orgs WHERE id = sqlc.arg(org)::uuid;

-- name: SetOrgChatPrivateTasks :one
SELECT hagane_set_org_chat_private_tasks(sqlc.arg(org_id)::uuid, sqlc.arg(allowed)::boolean)::boolean AS was;
