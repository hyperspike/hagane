-- Security findings, freezing and rules (00159). The detector's run as no
-- one; the owners' and the person's in the request's transaction, through
-- functions that check the caller may.

-- name: SecurityRuleSettingsAll :many
SELECT s.enterprise_id::uuid AS enterprise_id, s.rule_id::text AS rule_id, coalesce(s.mode, '')::text AS mode,
  coalesce(s.thresholds, '{}')::int[] AS thresholds, s.exclusions::uuid[] AS exclusions
FROM hagane_security_rule_settings_all() AS s;

-- name: SecurityExempt :many
SELECT e.enterprise_id::uuid AS enterprise_id, e.principal_id::uuid AS principal_id FROM hagane_security_exempt() AS e;

-- name: SecurityBaseline :one
SELECT hagane_security_baseline(sqlc.arg(enterprise_id)::uuid, sqlc.arg(rule)::text, sqlc.arg(group_key)::text,
  sqlc.arg(value)::text)::boolean AS known;

-- name: SecurityCredential :one
SELECT c.known::boolean AS found, c.kind::text AS kind, c.job::boolean AS job,
  coalesce(c.created_at, 'epoch')::timestamptz AS created_at
FROM hagane_security_credential(sqlc.arg(id)::uuid) AS c;

-- name: RaiseFinding :one
SELECT f.id::uuid AS id, f.raised::boolean AS raised
FROM hagane_raise_finding(sqlc.arg(enterprise_id)::uuid, sqlc.narg(org_id)::uuid, sqlc.arg(rule)::text, sqlc.arg(severity)::text,
  sqlc.arg(group_key)::text, sqlc.arg(mode)::text, sqlc.narg(principal_id)::uuid, sqlc.narg(credential_id)::uuid,
  sqlc.arg(run)::text, sqlc.arg(source_ip)::text, sqlc.arg(win)::interval, sqlc.arg(at)::timestamptz, sqlc.arg(count)::bigint,
  sqlc.arg(signals)::bigint[], sqlc.arg(summary)::jsonb) AS f;

-- name: FindingFreeze :one
SELECT hagane_finding_freeze(sqlc.arg(id)::uuid, sqlc.arg(target)::text, sqlc.narg(key)::uuid, sqlc.arg(at)::timestamptz)::text AS done;

-- name: FindingStepUp :one
SELECT hagane_finding_step_up(sqlc.arg(id)::uuid, sqlc.arg(at)::timestamptz)::text AS done;

-- name: FindingResponse :exec
SELECT hagane_finding_response(sqlc.arg(id)::uuid, sqlc.arg(response)::text);

-- name: SecurityFindings :many
SELECT f.* FROM hagane_security_findings(sqlc.narg(org_id)::uuid, sqlc.arg(state)::text, sqlc.arg(rule)::text,
  sqlc.narg(principal_id)::uuid, sqlc.narg(before_at)::timestamptz, sqlc.narg(before_id)::uuid, sqlc.arg(lim)::int) AS f;

-- name: SecurityFinding :one
SELECT f.* FROM hagane_security_finding(sqlc.narg(org_id)::uuid, sqlc.arg(id)::uuid) AS f;

-- name: MySecurityFindings :many
SELECT f.* FROM hagane_my_security_findings(sqlc.narg(before_at)::timestamptz, sqlc.narg(before_id)::uuid, sqlc.arg(lim)::int) AS f;

-- name: DecideFinding :one
SELECT d.result::text AS result, d.rule_id::text AS rule_id, d.was::text AS was
FROM hagane_decide_finding(sqlc.narg(org_id)::uuid, sqlc.arg(id)::uuid, sqlc.arg(state)::text, sqlc.arg(note)::text,
  sqlc.arg(at)::timestamptz) AS d;

-- name: SecurityRuleSettings :many
SELECT s.rule_id::text AS rule_id, coalesce(s.mode, '')::text AS mode, coalesce(s.thresholds, '{}')::int[] AS thresholds,
  coalesce(s.exclusions, '{}')::text[] AS exclusions, s.updated_at::timestamptz AS updated_at
FROM hagane_security_rule_settings() AS s;

-- name: SetSecurityRule :one
SELECT hagane_set_security_rule(sqlc.arg(rule)::text, sqlc.narg(mode)::text, sqlc.narg(thresholds)::int[],
  sqlc.arg(clear_thresholds)::boolean, sqlc.narg(exclusions)::text[], sqlc.arg(at)::timestamptz)::text AS result;

-- name: MemberCredentials :many
SELECT c.found::boolean AS found, coalesce(c.id, '00000000-0000-0000-0000-000000000000')::uuid AS id, c.kind::text AS kind,
  c.name::text AS name, coalesce(c.created_at, 'epoch')::timestamptz AS created_at, coalesce(c.last_used_at, 'epoch')::timestamptz AS last_used_at,
  coalesce(c.expires_at, 'epoch')::timestamptz AS expires_at, coalesce(c.frozen_at, 'epoch')::timestamptz AS frozen_at, c.frozen_reason::text AS frozen_reason,
  c.org_frozen::boolean AS org_frozen
FROM hagane_member_credentials(sqlc.narg(org_id)::uuid, sqlc.arg(login)::text) AS c;

-- name: SetFrozen :one
SELECT f.result::text AS result, coalesce(f.principal_id, '00000000-0000-0000-0000-000000000000')::uuid AS principal_id,
  coalesce(f.finding_id, '00000000-0000-0000-0000-000000000000')::uuid AS finding_id
FROM hagane_set_frozen(sqlc.narg(org_id)::uuid, sqlc.arg(login)::text, sqlc.narg(credential_id)::uuid, sqlc.arg(freezing)::boolean,
  sqlc.arg(reason)::text, sqlc.arg(state)::text, sqlc.arg(at)::timestamptz) AS f;

-- name: RevokeMemberCredential :one
SELECT r.result::text AS result, r.kind::text AS kind
FROM hagane_revoke_member_credential(sqlc.narg(org_id)::uuid, sqlc.arg(login)::text, sqlc.arg(id)::uuid, sqlc.arg(at)::timestamptz) AS r;

-- name: MyFreezes :many
SELECT f.scope::text AS scope, coalesce(f.credential_id, '00000000-0000-0000-0000-000000000000')::uuid AS credential_id, f.frozen_at::timestamptz AS frozen_at,
  f.reason::text AS reason, f.appealed::boolean AS appealed
FROM hagane_my_freezes() AS f;

-- name: SecurityAppeal :one
SELECT a.result::text AS result, coalesce(a.appeal_id, '00000000-0000-0000-0000-000000000000')::uuid AS appeal_id
FROM hagane_security_appeal(sqlc.arg(message)::text, sqlc.arg(at)::timestamptz) AS a;

-- name: MySecurityNotices :many
SELECT n.id::uuid AS id, coalesce(n.finding_id, '00000000-0000-0000-0000-000000000000')::uuid AS finding_id, coalesce(n.appeal_id, '00000000-0000-0000-0000-000000000000')::uuid AS appeal_id,
  n.reason::text AS reason, n.at::timestamptz AS at, coalesce(n.read_at, 'epoch')::timestamptz AS read_at, n.rule_id::text AS rule_id, n.severity::text AS severity,
  n.appeal_login::text AS appeal_login, n.appeal_message::text AS appeal_message,
  coalesce(n.impersonation_id, '00000000-0000-0000-0000-000000000000')::uuid AS impersonation_id, n.impersonator_login::text AS impersonator_login,
  n.impersonation_mode::text AS impersonation_mode, n.impersonation_reason::text AS impersonation_reason,
  coalesce(n.impersonation_ends_at, 'epoch')::timestamptz AS impersonation_ends_at,
  n.passkey_event::text AS passkey_event, n.actor_login::text AS actor_login,
  coalesce(n.passkey_check_id, '00000000-0000-0000-0000-000000000000')::uuid AS passkey_check_id
FROM hagane_my_security_notices(sqlc.arg(lim)::int) AS n;

-- name: SecurityNoticesDue :many
SELECT n.id::uuid AS id, n.address::text AS address, n.login::text AS login, n.reason::text AS reason,
  coalesce(n.finding_id, '00000000-0000-0000-0000-000000000000')::uuid AS finding_id, n.rule_id::text AS rule_id, n.severity::text AS severity,
  n.appeal_login::text AS appeal_login, n.at::timestamptz AS at,
  n.passkey_event::text AS passkey_event, n.actor_login::text AS actor_login
FROM hagane_security_notices_due(sqlc.arg(lim)::int) AS n;

-- name: SecurityNoticesSent :exec
SELECT hagane_security_notices_sent(sqlc.arg(ids)::uuid[]);

-- name: SecurityCustomRules :many
SELECT org_login::text AS org_login, id::text AS id, definition::jsonb AS definition, mode::text AS mode,
  exclusions::text[] AS exclusions, created_at::timestamptz AS created_at, updated_at::timestamptz AS updated_at
FROM hagane_security_rules(sqlc.narg(org_id)::uuid);

-- name: PutSecurityRule :one
SELECT hagane_put_security_rule(sqlc.narg(org_id)::uuid, sqlc.arg(rule_id)::text, sqlc.narg(definition)::jsonb,
  sqlc.narg(mode)::text, sqlc.narg(exclusions)::text[], sqlc.arg(create_rule)::boolean, sqlc.arg(at)::timestamptz)::text AS result;

-- name: DeleteSecurityRule :one
SELECT hagane_delete_security_rule(sqlc.narg(org_id)::uuid, sqlc.arg(rule_id)::text)::text AS result;

-- name: SecurityRulesAll :many
SELECT enterprise_id::uuid AS enterprise_id, coalesce(org_id, '00000000-0000-0000-0000-000000000000')::uuid AS org_id, id::text AS id, definition::jsonb AS definition,
  mode::text AS mode, exclusions::uuid[] AS exclusions, updated_at::timestamptz AS updated_at
FROM hagane_security_rules_all() ORDER BY enterprise_id, id;

-- name: SecurityRuleSettingsFor :many
SELECT rule_id::text AS rule_id, mode::text AS mode, thresholds::integer[] AS thresholds, exclusions::text[] AS exclusions,
  updated_at::timestamptz AS updated_at
FROM hagane_security_rule_settings_for(sqlc.arg(org_id)::uuid);

-- name: AgentRefused :one
SELECT coalesce(hagane_agent_refused(sqlc.arg(principal)::uuid, sqlc.narg(credential)::uuid, sqlc.narg(org)::uuid, sqlc.arg(event)::text,
  sqlc.arg(op)::text, sqlc.arg(method)::text, sqlc.arg(path)::text, sqlc.narg(body)::jsonb, sqlc.arg(digest)::text,
  sqlc.arg(approve)::boolean, sqlc.arg(detail)::jsonb, sqlc.arg(ip)::text, sqlc.arg(user_agent)::text, sqlc.arg(at)::timestamptz,
  sqlc.arg(expires)::timestamptz), '00000000-0000-0000-0000-000000000000')::uuid AS approval_id;

-- name: CredentialRun :one
SELECT hagane_credential_run(sqlc.arg(id)::uuid)::text AS run;

-- name: TaintEnter :one
SELECT t.refused::boolean AS refused, t.repos::int AS repos, t.untrusted::text AS untrusted, t.private::jsonb AS private
FROM hagane_taint_enter(sqlc.arg(run)::text, sqlc.arg(principal)::uuid, sqlc.narg(repo)::uuid, sqlc.arg(lim)::int,
  sqlc.arg(at)::timestamptz, sqlc.arg(ttl)::interval) AS t;

-- name: TaintMark :exec
SELECT hagane_taint_mark(sqlc.arg(run)::text, sqlc.arg(principal)::uuid, sqlc.arg(why)::text, sqlc.narg(owner)::uuid,
  sqlc.arg(what)::text, sqlc.arg(at)::timestamptz);

-- name: TaintSweep :one
SELECT hagane_taint_sweep(sqlc.arg(before)::timestamptz)::bigint AS swept;
