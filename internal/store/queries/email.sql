-- Email (00107): what a sender takes, and people's and orgs' settings.

-- name: EmailTake :many
SELECT id::uuid AS id, reason::text AS reason, event::text AS event, actor::text AS actor, part::text AS part,
  coalesce(part_id, '00000000-0000-0000-0000-000000000000')::uuid AS part_id, coalesce(text_, '')::text AS body,
  address::text AS address, token::uuid AS token, issue_id::uuid AS issue_id, owner::text AS owner, repo::text AS repo,
  number::bigint AS number, kind::text AS kind, title::text AS title, confidential::boolean AS confidential
FROM hagane_email_take(sqlc.arg(at)::timestamptz);

-- name: EmailDone :exec
SELECT hagane_email_done(sqlc.arg(ids)::uuid[]);

-- name: EmailDiscard :exec
SELECT hagane_email_discard();

-- name: EmailUnsubscribe :one
SELECT hagane_email_unsubscribe(sqlc.arg(token)::uuid, sqlc.arg(source_ip)::text, sqlc.arg(user_agent)::text, sqlc.arg(at)::timestamptz)::boolean AS ok;

-- name: LoginEmail :exec
SELECT hagane_login_email(sqlc.arg(provider_id)::uuid, sqlc.arg(subject)::text, sqlc.arg(email)::text);

-- name: MyEmail :one
SELECT address::text AS address, reasons::text[] AS reasons FROM hagane_my_email();

-- name: SetEmailReasons :exec
INSERT INTO email_preferences (principal_id, reasons) VALUES (hagane_current_principal(), sqlc.arg(reasons)::text[])
ON CONFLICT (principal_id) DO UPDATE SET reasons = excluded.reasons;

-- name: OrgEmailContent :one
SELECT email_content FROM orgs WHERE id = sqlc.arg(org_id);

-- name: SetOrgEmailContent :one
SELECT hagane_set_org_email(sqlc.arg(org_id)::uuid, sqlc.arg(content)::text)::text AS was;

-- name: EmailTakeChat :many
SELECT x.id::uuid AS id, x.reason::text AS reason, x.event::text AS event, x.actor::text AS actor, x.part_id::uuid AS part_id,
  coalesce(x.text_, '')::text AS body, x.address::text AS address, x.token::uuid AS token, x.conversation_id::uuid AS conversation_id,
  x.kind::text AS kind, x.name::text AS name, x.owner::text AS owner
FROM hagane_email_take_chat(sqlc.arg(at)::timestamptz) AS x;
