-- Chat, CH1 (00169, docs/design/chat.md).

-- name: ChatThreadAccess :one
SELECT hagane_chat_thread_access(sqlc.arg(issue)::uuid)::text AS access;

-- name: ChatThreadReads :one
SELECT hagane_chat_reads_issue(sqlc.arg(issue)::uuid)::boolean AS reads;

-- name: ChatOrgEnabled :one
SELECT chat_enabled FROM orgs WHERE id = sqlc.arg(org)::uuid;

-- name: ChatConversationState :one
-- A conversation's last message and how far the caller has read it; zero
-- for a thread nobody has written in yet.
SELECT coalesce((SELECT v.last_pos FROM conversations v WHERE v.id = sqlc.arg(conversation)::uuid), 0)::bigint AS last_pos,
  coalesce((SELECT r.pos FROM chat_read_markers r WHERE r.conversation_id = sqlc.arg(conversation)::uuid
    AND r.principal_id = hagane_current_principal()), 0)::bigint AS read_pos;

-- name: ChatMessagesBefore :many
-- The newest messages before pos (0: the newest of all), newest first.
SELECT m.id, m.conversation_id, m.author_id, m.on_behalf_of,
  CASE WHEN m.deleted_at IS NULL THEN m.body ELSE '' END::text AS body,
  m.reply_to, m.pos, m.seq, m.created_at, m.edited_at, m.deleted_at,
  (SELECT count(*) FROM chat_message_edits e WHERE e.message_id = m.id)::int AS edits, m.notice
FROM chat_messages m
WHERE m.conversation_id = sqlc.arg(conversation)::uuid AND (sqlc.arg(before)::bigint = 0 OR m.pos < sqlc.arg(before)::bigint)
ORDER BY m.pos DESC LIMIT sqlc.arg(lim)::int;

-- name: ChatMessagesAfter :many
-- The messages after pos, oldest first.
SELECT m.id, m.conversation_id, m.author_id, m.on_behalf_of,
  CASE WHEN m.deleted_at IS NULL THEN m.body ELSE '' END::text AS body,
  m.reply_to, m.pos, m.seq, m.created_at, m.edited_at, m.deleted_at,
  (SELECT count(*) FROM chat_message_edits e WHERE e.message_id = m.id)::int AS edits, m.notice
FROM chat_messages m
WHERE m.conversation_id = sqlc.arg(conversation)::uuid AND m.pos > sqlc.arg(after)::bigint
ORDER BY m.pos LIMIT sqlc.arg(lim)::int;

-- name: ChatMessagesByID :many
SELECT m.id, m.conversation_id, m.author_id, m.on_behalf_of,
  CASE WHEN m.deleted_at IS NULL THEN m.body ELSE '' END::text AS body,
  m.reply_to, m.pos, m.seq, m.created_at, m.edited_at, m.deleted_at,
  (SELECT count(*) FROM chat_message_edits e WHERE e.message_id = m.id)::int AS edits, m.notice
FROM chat_messages m
WHERE m.id = ANY(sqlc.arg(ids)::uuid[])
ORDER BY m.pos;

-- name: ChatChanges :many
-- What changed in each conversation after its cursor: messages new,
-- edited, deleted or reacted to, oldest change first.
SELECT m.id, m.conversation_id, m.author_id, m.on_behalf_of,
  CASE WHEN m.deleted_at IS NULL THEN m.body ELSE '' END::text AS body,
  m.reply_to, m.pos, m.seq, m.created_at, m.edited_at, m.deleted_at,
  (SELECT count(*) FROM chat_message_edits e WHERE e.message_id = m.id)::int AS edits, m.notice
FROM chat_messages m
JOIN unnest(sqlc.arg(conversations)::uuid[]) WITH ORDINALITY AS c(id, n)
  ON m.conversation_id = c.id AND m.seq > (sqlc.arg(afters)::bigint[])[c.n]
ORDER BY m.seq LIMIT sqlc.arg(lim)::int;

-- name: ChatLastSeqs :many
-- Each conversation's newest change: a new follower starts after it.
SELECT m.conversation_id, max(m.seq)::bigint AS seq FROM chat_messages m
WHERE m.conversation_id = ANY(sqlc.arg(conversations)::uuid[]) GROUP BY m.conversation_id;

-- name: ChatMarkers :many
-- How far the caller has read each conversation.
SELECT r.conversation_id, r.pos FROM chat_read_markers r
WHERE r.principal_id = hagane_current_principal() AND r.conversation_id = ANY(sqlc.arg(conversations)::uuid[]);

-- name: ChatReadable :many
-- The conversations of those named that the request reads.
SELECT c::uuid AS id FROM unnest(sqlc.arg(conversations)::uuid[]) AS c WHERE hagane_chat_reads(c);

-- name: ChatReplies :many
-- The messages others answer, for a short quote: who and the start.
SELECT m.id, m.author_id, m.on_behalf_of, m.pos,
  CASE WHEN m.deleted_at IS NULL THEN left(m.body, 140) ELSE '' END::text AS excerpt
FROM chat_messages m WHERE m.id = ANY(sqlc.arg(ids)::uuid[]);

-- name: ChatReactionCounts :many
SELECT r.message_id, r.content, count(*)::int AS n, bool_or(r.principal_id = hagane_current_principal())::boolean AS mine
FROM chat_reactions r WHERE r.message_id = ANY(sqlc.arg(ids)::uuid[])
GROUP BY r.message_id, r.content;

-- name: ChatMessageEdits :many
-- What a message said before each edit, oldest first.
SELECT e.body, e.replaced_at FROM chat_message_edits e
WHERE e.message_id = sqlc.arg(message)::uuid ORDER BY e.replaced_at;

-- name: ChatPost :one
SELECT m.id, m.conversation_id, m.pos FROM hagane_chat_post(sqlc.arg(conversation)::uuid, sqlc.arg(body)::text,
  sqlc.narg(reply_to)::uuid, sqlc.arg(at)::timestamptz) m;

-- name: ChatEdit :one
SELECT m.id, m.conversation_id, m.pos FROM hagane_chat_edit(sqlc.arg(id)::uuid, sqlc.arg(body)::text, sqlc.arg(at)::timestamptz) m;

-- name: ChatDelete :one
SELECT m.id, m.conversation_id, m.pos FROM hagane_chat_delete(sqlc.arg(id)::uuid, sqlc.arg(at)::timestamptz) m;

-- name: ChatReact :one
SELECT m.id, m.conversation_id, m.pos FROM hagane_chat_react(sqlc.arg(id)::uuid, sqlc.arg(content)::text,
  sqlc.arg(on_)::boolean, sqlc.arg(at)::timestamptz) m;

-- name: ChatMarkRead :one
SELECT hagane_chat_mark_read(sqlc.arg(conversation)::uuid, sqlc.arg(pos)::bigint, sqlc.arg(at)::timestamptz)::bigint AS pos;

-- name: SetChatAttachments :exec
SELECT hagane_set_chat_attachments(sqlc.arg(message)::uuid, sqlc.arg(named)::uuid[], sqlc.arg(seen)::uuid[]);

-- name: SetOrgChat :one
SELECT hagane_set_org_chat(sqlc.arg(org_id)::uuid, sqlc.arg(enabled)::boolean)::boolean AS was;

-- name: ChatUserSettings :one
SELECT coalesce((SELECT s.enter_sends FROM chat_user_settings s WHERE s.principal_id = hagane_current_principal()), true)::boolean AS enter_sends,
  coalesce((SELECT s.inline_images FROM chat_user_settings s WHERE s.principal_id = hagane_current_principal()), true)::boolean AS inline_images,
  coalesce((SELECT s.chat_off FROM chat_user_settings s WHERE s.principal_id = hagane_current_principal()), false)::boolean AS chat_off,
  hagane_chat_reasons()::text[] AS chat_reasons;

-- name: SetChatReasons :exec
INSERT INTO chat_user_settings (principal_id, chat_reasons, updated_at)
VALUES (hagane_current_principal(), sqlc.arg(reasons)::text[], sqlc.arg(at)::timestamptz)
ON CONFLICT (principal_id) DO UPDATE SET chat_reasons = EXCLUDED.chat_reasons, updated_at = EXCLUDED.updated_at;

-- name: SetChatUserSettings :exec
INSERT INTO chat_user_settings (principal_id, enter_sends, inline_images, chat_off, updated_at)
VALUES (hagane_current_principal(), sqlc.arg(enter_sends)::boolean, sqlc.arg(inline_images)::boolean, sqlc.arg(chat_off)::boolean,
  sqlc.arg(at)::timestamptz)
ON CONFLICT (principal_id) DO UPDATE SET enter_sends = EXCLUDED.enter_sends, inline_images = EXCLUDED.inline_images,
  chat_off = EXCLUDED.chat_off, updated_at = EXCLUDED.updated_at;

-- name: OrgChatRetention :one
SELECT chat_retention_channel_days, chat_retention_thread_days FROM orgs WHERE id = sqlc.arg(org)::uuid;

-- name: SetOrgChatRetention :one
SELECT channel_was, thread_was FROM hagane_set_org_chat_retention(sqlc.arg(org_id)::uuid,
  sqlc.narg(channel_days)::int, sqlc.narg(thread_days)::int);

-- name: EnterpriseChatRetention :one
SELECT chat_retention_direct_days FROM enterprises WHERE id = sqlc.arg(enterprise_id)::uuid;

-- name: SetEnterpriseChatRetention :one
SELECT ok::boolean AS ok, was FROM hagane_set_enterprise_chat_retention(sqlc.arg(enterprise_id)::uuid, sqlc.narg(days)::int);

-- name: ExpireChat :one
-- For the expiry worker (no principal): deletes up to lim expired messages.
SELECT hagane_chat_expire(sqlc.arg(at)::timestamptz, sqlc.arg(lim)::int)::bigint AS n;

-- name: ChatTaskScope :one
-- The task the caller's credential is the token of; the zero id for none.
SELECT coalesce(hagane_chat_task_scope(), '00000000-0000-0000-0000-000000000000')::uuid AS task;

-- name: ChatSteerers :many
SELECT x::uuid AS id FROM hagane_chat_steerers(sqlc.arg(authors)::uuid[]) AS x;

-- name: ChatTaskNumber :one
-- A task thread's task's number in its repo.
SELECT coalesce((SELECT x.number FROM hagane_chat_task_of(sqlc.arg(task)::uuid) x), 0)::bigint AS number;

-- name: ChatMentionTask :one
-- Starts the task a just-posted message asks for, if any (00219).
SELECT coalesce(x.task_id, '00000000-0000-0000-0000-000000000000')::uuid AS task_id,
  coalesce(x.notice_id, '00000000-0000-0000-0000-000000000000')::uuid AS notice_id
FROM hagane_chat_mention_task(sqlc.arg(message)::uuid, sqlc.arg(mentions)::text[], sqlc.arg(at)::timestamptz) x;

-- name: ChatMessageTasks :many
SELECT x.message_id::uuid AS message_id, x.number::bigint AS number, x.repository::text AS repository
FROM hagane_chat_message_tasks(sqlc.arg(ids)::uuid[]) x;

-- name: ChatNoticeBudget :one
SELECT coalesce(x.outcome, '')::text AS outcome, coalesce(x.scope, '')::text AS scope, coalesce(x.lim, 0)::bigint AS lim,
  coalesce(x.org, '')::text AS org, coalesce(x.agent, '')::text AS agent, coalesce(x.can_raise, false)::boolean AS can_raise
FROM hagane_chat_notice_budget(sqlc.arg(message)::uuid) x;
