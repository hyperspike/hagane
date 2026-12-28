-- name: NotifyEvents :many
SELECT x.enterprise_id::uuid AS enterprise_id, x.seq::bigint AS seq, x.type::text AS type,
  coalesce(x.repo_id, '00000000-0000-0000-0000-000000000000')::uuid AS repo_id, coalesce(x.actor_id, '00000000-0000-0000-0000-000000000000')::uuid AS actor_id,
  coalesce(x.payload, 'null'::jsonb)::jsonb AS payload, x.at::timestamptz AS at
FROM hagane_notify_events(sqlc.arg(types)::text[], sqlc.arg(lim)::int) AS x;

-- name: NotifyAdvance :one
SELECT hagane_notify_advance(sqlc.arg(enterprise)::uuid, sqlc.arg(upto)::bigint)::boolean AS moved;

-- name: Notify :one
SELECT hagane_notify(sqlc.arg(enterprise)::uuid, sqlc.arg(seq)::bigint, sqlc.arg(repo_id)::uuid, sqlc.arg(number)::bigint,
  sqlc.narg(actor)::uuid, sqlc.arg(type)::text, sqlc.arg(part)::text, sqlc.narg(part_id)::uuid, sqlc.arg(people)::text[],
  sqlc.arg(teams)::text[], sqlc.arg(assignee)::text, sqlc.arg(reviewer)::text, sqlc.arg(review_team)::text,
  sqlc.arg(opened)::boolean, sqlc.arg(everyone)::boolean, sqlc.arg(at)::timestamptz)::int AS notified;

-- name: ListNotifications :many
-- The caller's, newest first, of threads and conversations they can still
-- read (RLS; hagane_chat_reads for a conversation).
SELECT n.subject::uuid AS subject, n.conversation_id, n.reason, n.state, n.event, n.actor_id, n.part, n.part_id, n.updated_at,
  coalesce(i.number, 0)::bigint AS number, coalesce(i.title, '')::text AS title, coalesce(i.kind, '')::text AS kind,
  coalesce(i.state, '')::text AS issue_state, i.state_reason, coalesce(o.login, '')::text AS owner, coalesce(r.name, '')::text AS repo,
  coalesce(p.draft, false)::boolean AS draft, (p.merged_at IS NOT NULL)::boolean AS merged,
  coalesce(v.kind, '')::text AS conversation_kind, coalesce(v.name, '')::text AS conversation_name, coalesce(vo.login, '')::text AS conversation_org,
  -- Access (00231): to what, by name.
  (CASE WHEN n.access_org_id IS NOT NULL THEN 'org' WHEN n.access_team_id IS NOT NULL THEN 'team'
        WHEN n.access_repo_id IS NOT NULL THEN 'repo' WHEN n.access_agent_id IS NOT NULL THEN 'agent'
        WHEN n.access_token_approval_id IS NOT NULL THEN 'token'
        WHEN n.tenant_key_enterprise_id IS NOT NULL THEN 'tenant_key' WHEN n.storage_id IS NOT NULL THEN 'storage' ELSE '' END)::text AS access_kind,
  coalesce(ao.login, tao.login || '/' || at.slug, aro.login || '/' || ar.name, aao.login || '/' || aa.login, aa.login,
           hagane_token_approval_label(n.access_token_approval_id), tke.slug, hagane_storage_notice_org(n.storage_id), '')::text AS access_name,
  -- A release (00268): its tag and title, and its repo.
  coalesce(rl.tag, '')::text AS release_tag, coalesce(nullif(rl.title, ''), rl.tag, '')::text AS release_title,
  coalesce(rlo.login || '/' || rlr.name, '')::text AS release_repo,
  -- A security advisory (00340): its id and summary, and its repo.
  coalesce(sa.ghsa_id, '')::text AS advisory_ghsa_id, coalesce(sa.summary, '')::text AS advisory_summary,
  coalesce(sa.state, '')::text AS advisory_state, coalesce(sao.login || '/' || sar.name, '')::text AS advisory_repo
FROM notifications n
LEFT JOIN issues i ON i.id = n.issue_id AND i.deleted_at IS NULL
LEFT JOIN repos r ON r.id = i.repo_id AND r.deleted_at IS NULL LEFT JOIN orgs o ON o.id = r.org_id AND o.deleted_at IS NULL
LEFT JOIN pulls p ON p.issue_id = i.id
LEFT JOIN conversations v ON v.id = n.conversation_id
LEFT JOIN orgs vo ON vo.id = v.org_id
LEFT JOIN orgs ao ON ao.id = n.access_org_id AND ao.deleted_at IS NULL
LEFT JOIN teams at ON at.id = n.access_team_id AND at.deleted_at IS NULL LEFT JOIN orgs tao ON tao.id = at.org_id AND tao.deleted_at IS NULL
LEFT JOIN repos ar ON ar.id = n.access_repo_id AND ar.deleted_at IS NULL LEFT JOIN orgs aro ON aro.id = ar.org_id AND aro.deleted_at IS NULL
LEFT JOIN principals aa ON aa.id = n.access_agent_id AND aa.deleted_at IS NULL LEFT JOIN orgs aao ON aao.id = aa.org_id AND aao.deleted_at IS NULL
LEFT JOIN releases rl ON rl.id = n.release_id AND NOT rl.draft
-- Your enterprise's own key (00530).
LEFT JOIN enterprises tke ON tke.id = n.tenant_key_enterprise_id
LEFT JOIN repos rlr ON rlr.id = rl.repo_id AND rlr.deleted_at IS NULL LEFT JOIN orgs rlo ON rlo.id = rlr.org_id AND rlo.deleted_at IS NULL
LEFT JOIN security_advisories sa ON sa.id = n.advisory_id
LEFT JOIN repos sar ON sar.id = sa.repo_id AND sar.deleted_at IS NULL LEFT JOIN orgs sao ON sao.id = sar.org_id AND sao.deleted_at IS NULL
WHERE n.principal_id = hagane_current_principal() AND n.state = ANY(sqlc.arg(states)::text[])
  AND ((n.issue_id IS NOT NULL AND o.id IS NOT NULL AND (i.kind = 'issue' OR p.issue_id IS NOT NULL))
    OR (n.conversation_id IS NOT NULL AND hagane_chat_reads(n.conversation_id))
    OR ao.id IS NOT NULL OR tao.id IS NOT NULL OR aro.id IS NOT NULL OR aa.id IS NOT NULL
    -- A decision on your token's approval (00246).
    OR hagane_token_approval_label(n.access_token_approval_id) IS NOT NULL
    OR tke.id IS NOT NULL
    -- Its org's storage filling (00510), while you may see it.
    OR hagane_storage_notice_org(n.storage_id) IS NOT NULL
    OR (rlo.id IS NOT NULL AND 'repo.contents.read' = ANY(hagane_request_repo_perms(rlr.id)))
    -- An advisory you still see (its row policy).
    OR sao.id IS NOT NULL)
  -- Your Hagane conversation (00230): only what you route to chat.
  AND (NOT sqlc.arg(chat_route)::boolean OR n.reason = ANY(hagane_chat_reasons()))
  AND (sqlc.narg(before_at)::timestamptz IS NULL OR (n.updated_at, n.subject) < (sqlc.narg(before_at), sqlc.narg(before_id)::uuid))
ORDER BY n.updated_at DESC, n.subject DESC LIMIT sqlc.arg(lim);

-- name: CountUnread :one
-- At most lim.
SELECT count(*) FROM (
  SELECT 1 FROM notifications n
  LEFT JOIN issues i ON i.id = n.issue_id AND i.deleted_at IS NULL
  LEFT JOIN repos r ON r.id = i.repo_id AND r.deleted_at IS NULL LEFT JOIN orgs o ON o.id = r.org_id AND o.deleted_at IS NULL
  LEFT JOIN pulls p ON p.issue_id = i.id
  WHERE n.principal_id = hagane_current_principal() AND n.state = 'unread'
    AND ((n.issue_id IS NOT NULL AND o.id IS NOT NULL AND (i.kind = 'issue' OR p.issue_id IS NOT NULL))
      OR (n.conversation_id IS NOT NULL AND hagane_chat_reads(n.conversation_id))
      OR EXISTS (SELECT 1 FROM orgs x WHERE x.id = n.access_org_id AND x.deleted_at IS NULL)
      OR EXISTS (SELECT 1 FROM teams x JOIN orgs y ON y.id = x.org_id AND y.deleted_at IS NULL WHERE x.id = n.access_team_id AND x.deleted_at IS NULL)
      OR EXISTS (SELECT 1 FROM repos x JOIN orgs y ON y.id = x.org_id AND y.deleted_at IS NULL WHERE x.id = n.access_repo_id AND x.deleted_at IS NULL)
      OR EXISTS (SELECT 1 FROM principals x WHERE x.id = n.access_agent_id AND x.deleted_at IS NULL)
      OR hagane_token_approval_label(n.access_token_approval_id) IS NOT NULL
      OR n.tenant_key_enterprise_id IS NOT NULL
      OR hagane_storage_notice_org(n.storage_id) IS NOT NULL
      OR EXISTS (SELECT 1 FROM releases x JOIN repos y ON y.id = x.repo_id AND y.deleted_at IS NULL
        WHERE x.id = n.release_id AND NOT x.draft AND 'repo.contents.read' = ANY(hagane_request_repo_perms(y.id)))
      OR EXISTS (SELECT 1 FROM security_advisories x JOIN repos y ON y.id = x.repo_id AND y.deleted_at IS NULL
        JOIN orgs z ON z.id = y.org_id AND z.deleted_at IS NULL WHERE x.id = n.advisory_id))
    AND (NOT sqlc.arg(chat_route)::boolean OR n.reason = ANY(hagane_chat_reasons()))
  LIMIT sqlc.arg(lim)::int) x;

-- name: MarkNotification :execrows
-- By its subject: the issue's id, or the conversation's.
UPDATE notifications SET state = sqlc.arg(state) WHERE principal_id = hagane_current_principal() AND subject = sqlc.arg(subject)::uuid
  AND updated_at <= sqlc.arg(upto)::timestamptz;

-- name: MarkNotifications :execrows
UPDATE notifications SET state = sqlc.arg(state) WHERE principal_id = hagane_current_principal()
  AND state = ANY(sqlc.arg(states)::text[]) AND updated_at <= sqlc.arg(upto)::timestamptz;

-- name: IssueSubscription :one
-- '' for the default, and for no notification.
SELECT coalesce((SELECT s.level FROM issue_subscriptions s WHERE s.principal_id = hagane_current_principal() AND s.issue_id = sqlc.arg(issue_id)::uuid), '')::text AS level,
  coalesce((SELECT n.state FROM notifications n WHERE n.principal_id = hagane_current_principal() AND n.issue_id = sqlc.arg(issue_id)::uuid), '')::text AS notification,
  coalesce((SELECT n.updated_at FROM notifications n WHERE n.principal_id = hagane_current_principal() AND n.issue_id = sqlc.arg(issue_id)::uuid), 'epoch')::timestamptz AS notified_at;

-- name: SetIssueSubscription :exec
INSERT INTO issue_subscriptions (principal_id, issue_id, level, at)
VALUES (hagane_current_principal(), sqlc.arg(issue_id), sqlc.arg(level), sqlc.arg(at))
ON CONFLICT (principal_id, issue_id) DO UPDATE SET level = excluded.level, at = excluded.at;

-- name: ClearIssueSubscription :exec
DELETE FROM issue_subscriptions WHERE principal_id = hagane_current_principal() AND issue_id = sqlc.arg(issue_id);

-- name: RepoSubscription :one
SELECT coalesce((SELECT s.level FROM repo_subscriptions s WHERE s.principal_id = hagane_current_principal() AND s.repo_id = sqlc.arg(repo_id)), '')::text AS level;

-- name: SetRepoSubscription :exec
INSERT INTO repo_subscriptions (principal_id, repo_id, level, at)
VALUES (hagane_current_principal(), sqlc.arg(repo_id), sqlc.arg(level), sqlc.arg(at))
ON CONFLICT (principal_id, repo_id) DO UPDATE SET level = excluded.level, at = excluded.at;

-- name: ClearRepoSubscription :exec
DELETE FROM repo_subscriptions WHERE principal_id = hagane_current_principal() AND repo_id = sqlc.arg(repo_id);

-- name: Mentionable :many
SELECT m.login::text AS login, m.name::text AS name, m.kind::text AS kind
FROM hagane_mentionable(sqlc.arg(repo_id)::uuid, sqlc.arg(term)::text, sqlc.arg(lim)::int) AS m;

-- name: NotifyReviewTexts :many
SELECT x::text AS body FROM hagane_notify_review_texts(sqlc.arg(review)::uuid) AS x;

-- name: ChatNotifyNext :many
SELECT x.message_id::uuid AS message_id, x.kind::text AS kind, x.body::text AS body, coalesce(x.old_body, '')::text AS old_body,
  x.author_kind::text AS author_kind
FROM hagane_chat_notify_next(sqlc.arg(lim)::int) AS x;

-- name: ChatNotifyMessage :one
SELECT hagane_chat_notify_message(sqlc.arg(message)::uuid, sqlc.arg(people)::text[], sqlc.arg(teams)::text[],
  sqlc.arg(paged)::text, sqlc.arg(edit)::boolean, sqlc.arg(at)::timestamptz)::int AS notified;

-- name: ChatMayPage :one
SELECT hagane_chat_may_page(sqlc.arg(conversation)::uuid)::boolean AS may;

-- name: ChatMute :one
SELECT hagane_chat_mute(sqlc.arg(conversation)::uuid, sqlc.arg(muted)::boolean)::boolean AS was;

-- name: ChatMentionable :many
SELECT m.login::text AS login, m.name::text AS name, m.kind::text AS kind
FROM hagane_chat_mentionable(sqlc.arg(conversation)::uuid, sqlc.arg(term)::text, sqlc.arg(lim)::int) AS m;

-- name: ChatEmailDelay :one
SELECT coalesce((SELECT s.email_delay FROM chat_user_settings s WHERE s.principal_id = hagane_current_principal()), 120)::int AS email_delay;

-- name: SetChatEmailDelay :exec
-- How long the caller's chat mail waits. Its other settings keep their
-- defaults when it has none yet.
INSERT INTO chat_user_settings (principal_id, email_delay, updated_at)
VALUES (hagane_current_principal(), sqlc.arg(email_delay)::int, sqlc.arg(at)::timestamptz)
ON CONFLICT (principal_id) DO UPDATE SET email_delay = EXCLUDED.email_delay, updated_at = EXCLUDED.updated_at;
